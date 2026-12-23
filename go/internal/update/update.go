// Package update brings a machine that ansible/ has set up to the newest
// release. It runs on the machine itself, not in a container: see
// docker-compose/systemd/brickstock-update.service.
package update

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	repository = "benascode/brickstock"
	image      = "ghcr.io/" + repository
	// The only one that may publish releases.
	workflow = "https://github.com/" + repository + "/.github/workflows/release.yml"
	issuer   = "https://token.actions.githubusercontent.com"
	setting  = "BRICKSTOCK_VERSION="
)

type updater struct {
	dir      string // Compose files and .env
	units    string // systemd
	program  string // this program on the machine
	registry string
	run      func(ctx context.Context, name string, args ...string) (string, error)
	probe    func(ctx context.Context, domain string) error
}

// Run updates to the newest release with the same first number. A new first
// number means that something has to be done by hand.
func Run(ctx context.Context) error {
	dir := "/opt/brickstock/docker-compose"
	return (&updater{dir, "/etc/systemd/system", "/usr/local/lib/brickstock", "https://ghcr.io", func(ctx context.Context, name string, args ...string) (string, error) {
		c := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: fixed commands, versions are checked
		c.Dir = dir
		var out, errs bytes.Buffer
		c.Stdout, c.Stderr = &out, &errs
		if err := c.Run(); err != nil {
			return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(errs.String()))
		}
		return strings.TrimSpace(out.String()), nil
	}, probe}).update(ctx)
}

func (u *updater) file(name string) string { return filepath.Join(u.dir, name) }

const (
	newFiles = ".new"
	oldFiles = ".previous"
	// The version that is being installed. If the file is still there at the
	// next start, the machine was interrupted.
	updating = ".updating"
	// The newest version that did not start. Nothing up to it is tried again: it
	// may have changed the tables already.
	updateFailed = ".update-failed"
)

// pause stops the jobs that must not run while containers are replaced. The
// unit starts the timers again, also if this program is killed.
func (u *updater) pause(ctx context.Context) error {
	_, err := u.run(ctx, "systemctl", "stop", "brickstock-heal.timer", "brickstock-files.timer", "brickstock-backup.timer",
		"brickstock-restore-test.timer", "brickstock-heal.service", "brickstock-restore-test.service")
	return err
}

func (u *updater) update(ctx context.Context) error {
	if next, err := os.ReadFile(u.file(updating)); err == nil {
		return u.back(ctx, string(next), errors.New("the update was interrupted"))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	current, err := u.current(ctx)
	if err != nil {
		return err
	}
	versions, err := u.versions(ctx)
	if err != nil {
		return err
	}
	failed, err := os.ReadFile(u.file(updateFailed))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	next := newest(versions, current, string(failed))
	if next == current {
		slog.Info("up to date", "version", current)
		return nil
	}
	slog.Info("updating", "from", current, "to", next)

	// Nothing changes on the machine until all of this has worked.
	digest, err := u.fetch(ctx, next)
	if err != nil {
		return err
	}
	if err := u.extract(ctx, digest); err != nil {
		return err
	}
	if err := u.pause(ctx); err != nil {
		return err
	}
	for _, unit := range []string{"brickstock-files.service", "brickstock-backup.service"} {
		if _, err := u.run(ctx, "systemctl", "start", unit); err != nil {
			return fmt.Errorf("no update without a backup: %w", err)
		}
	}
	if err := u.keep(); err != nil {
		return err
	}
	if err := writeFile(u.file(updating), []byte(next), 0o600); err != nil {
		return err
	}

	if err := u.install(ctx, next, digest); err != nil {
		return u.back(ctx, next, err)
	}
	if err := remove(u.file(updating)); err != nil {
		return err
	}
	slog.Info("updated", "version", next)
	if err := copyFile(u.file(newFiles+"/brickstock"), u.program, 0o755); err != nil {
		return fmt.Errorf("cannot replace the updater: %w", err)
	}
	if _, err := u.run(ctx, "docker", "image", "rm", image+":"+current); err != nil {
		slog.Warn("cannot remove the old image", "error", err)
	}
	return nil
}

// install replaces the files and starts the new version, by the digest that was
// checked.
func (u *updater) install(ctx context.Context, version, digest string) error {
	files, err := list(u.file(newFiles))
	if err != nil {
		return err
	}
	proxy, err := u.replace(newFiles, files)
	if err != nil {
		return err
	}
	_, sum, _ := strings.Cut(digest, "@")
	if err := u.setVersion(version + "@" + sum); err != nil {
		return err
	}
	if _, err := u.run(ctx, "docker", "compose", "pull", "--quiet"); err != nil {
		return err
	}
	return u.start(ctx, proxy)
}

// back returns to the files, settings and images from before the update.
func (u *updater) back(ctx context.Context, next string, cause error) error {
	// Also if the machine is shutting down: do not stop halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	slog.Error("the update failed, going back", "version", next, "error", cause)
	cause = fmt.Errorf("version %s: %w", next, cause)
	// Without this note the same version is tried again, which is no reason to
	// stay down now.
	cause = errors.Join(cause, writeFile(u.file(updateFailed), []byte(next), 0o600))
	err := func() error {
		if err := u.pause(ctx); err != nil {
			return err
		}
		files, err := list(u.file(oldFiles))
		if err != nil {
			return err
		}
		added, err := list(u.file(newFiles))
		if err != nil {
			return err
		}
		for _, file := range added {
			if !slices.Contains(files, file) {
				if err := os.Remove(u.target(file)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
		}
		if _, err := u.replace(oldFiles, files); err != nil {
			return err
		}
		if err := copyFile(u.file(oldFiles+"/env"), u.file(".env"), 0o600); err != nil {
			return err
		}
		return u.start(ctx, true) // the proxy may run with the new file
	}()
	if err != nil {
		return errors.Join(cause, fmt.Errorf("the old version does not start either, look at it and restore the backup if needed: %w", err))
	}
	if err := remove(u.file(updating)); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, errors.New("the old version is running again"))
}

// current returns the version that is running.
func (u *updater) current(ctx context.Context) (string, error) {
	id, err := u.run(ctx, "docker", "compose", "ps", "--quiet", "web")
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New("brickstock is not running")
	}
	version, err := u.run(ctx, "docker", "inspect", "--format", `{{index .Config.Labels "org.opencontainers.image.version"}}`, id)
	if err == nil && parse(version) == nil {
		err = fmt.Errorf("the running image is not a release: %q", version)
	}
	return version, err
}

// versions asks the registry for all tags.
func (u *updater) versions(ctx context.Context) ([]string, error) {
	var token struct{ Token string }
	if err := getJSON(ctx, u.registry+"/token?scope=repository:"+repository+":pull", "", &token); err != nil {
		return nil, err
	}
	var all []string
	// Pages of 1000 names, in the order of the alphabet.
	for last := ""; ; {
		var list struct{ Tags []string }
		if err := getJSON(ctx, u.registry+"/v2/"+repository+"/tags/list?n=1000&last="+last, token.Token, &list); err != nil {
			return nil, err
		}
		all = append(all, list.Tags...)
		if len(list.Tags) < 1000 {
			return all, nil
		}
		last = list.Tags[len(list.Tags)-1]
	}
}

func getJSON(ctx context.Context, url, token string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", req.URL.Path, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 10<<20)).Decode(v)
}

var versionPattern = regexp.MustCompile(`^(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})$`)

func parse(version string) []int {
	m := versionPattern.FindStringSubmatch(version)
	if m == nil {
		return nil
	}
	var numbers []int
	for _, s := range m[1:] {
		n, _ := strconv.Atoi(s) // digits only
		numbers = append(numbers, n)
	}
	return numbers
}

// newest returns the highest version with the first number of the current one.
func newest(versions []string, current, failed string) string {
	best := current
	for _, v := range versions {
		n := parse(v)
		if n == nil || n[0] != parse(current)[0] || slices.Compare(n, parse(failed)) <= 0 {
			continue
		}
		if slices.Compare(n, parse(best)) > 0 {
			best = v
		}
	}
	return best
}

// fetch downloads the image and checks that the release workflow of this
// repository has built it from the tag of the version.
func (u *updater) fetch(ctx context.Context, version string) (string, error) {
	name := image + ":" + version
	if _, err := u.run(ctx, "docker", "pull", "--quiet", name); err != nil {
		return "", err
	}
	digest, err := u.run(ctx, "docker", "image", "inspect", "--format", "{{index .RepoDigests 0}}", name)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(digest, image+"@sha256:") {
		return "", fmt.Errorf("unexpected digest %q", digest)
	}
	if _, err := u.run(ctx, "cosign", "verify-attestation", "--new-bundle-format", "--type", "https://slsa.dev/provenance/v1",
		"--certificate-oidc-issuer", issuer, "--certificate-identity", workflow+"@refs/tags/v"+version, digest); err != nil {
		return "", fmt.Errorf("the origin of the image is not proven: %w", err)
	}
	return digest, nil
}

// extract copies this program, the Compose files and the units of the image.
func (u *updater) extract(ctx context.Context, digest string) error {
	to := u.file(newFiles)
	if err := os.RemoveAll(to); err != nil {
		return err
	}
	id, err := u.run(ctx, "docker", "create", digest)
	if err != nil {
		return err
	}
	_, err = u.run(ctx, "docker", "cp", id+":/docker-compose", to)
	if err == nil {
		_, err = u.run(ctx, "docker", "cp", id+":/brickstock", to+"/brickstock")
	}
	_, rerr := u.run(ctx, "docker", "rm", "--volumes", id)
	return errors.Join(err, rerr)
}

// target says where a file of the image belongs.
func (u *updater) target(file string) string {
	if unit, ok := strings.CutPrefix(file, "systemd/"); ok {
		return filepath.Join(u.units, unit)
	}
	return filepath.Join(u.dir, file)
}

// list returns the files that belong to a version, without the program and .env.
func list(dir string) (files []string, err error) {
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a file", path)
		}
		file, err := filepath.Rel(dir, path)
		if file != "brickstock" && file != "env" {
			files = append(files, file)
		}
		return err
	})
	if err == nil && !slices.Contains(files, "compose.yml") {
		err = fmt.Errorf("%s has no compose.yml", dir)
	}
	return files, err
}

// keep copies the settings and the present version of all files that the update
// replaces.
func (u *updater) keep() error {
	files, err := list(u.file(newFiles))
	if err != nil {
		return err
	}
	to := u.file(oldFiles)
	if err := os.RemoveAll(to); err != nil {
		return err
	}
	for _, file := range files {
		if err := copyFile(u.target(file), filepath.Join(to, file), 0o644); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return copyFile(u.file(".env"), filepath.Join(to, "env"), 0o600)
}

// replace installs files and reports whether the ones of the proxy are new.
func (u *updater) replace(from string, files []string) (proxy bool, err error) {
	for _, file := range files {
		source := filepath.Join(u.file(from), file)
		if file == "Caddyfile" {
			before, err := os.ReadFile(u.target(file))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
			after, err := os.ReadFile(source) //nolint:gosec // G304: fixed name
			if err != nil {
				return false, err
			}
			proxy = !bytes.Equal(before, after)
		}
		if err := copyFile(source, u.target(file), 0o644); err != nil {
			return false, err
		}
	}
	return proxy, nil
}

// start runs what the files and settings say, only with images that are here.
func (u *updater) start(ctx context.Context, proxy bool) error {
	if _, err := u.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if _, err := u.run(ctx, "docker", "compose", "up", "--detach", "--pull", "never", "--no-build", "--wait", "--wait-timeout", "300", "--remove-orphans"); err != nil {
		return err
	}
	if proxy { // it has the old file open
		if _, err := u.run(ctx, "docker", "compose", "restart", "caddy"); err != nil {
			return err
		}
	}
	env, err := os.ReadFile(u.file(".env"))
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(env)) {
		if domain, ok := strings.CutPrefix(strings.TrimSpace(line), "BRICKSTOCK_DOMAIN="); ok {
			return u.probe(ctx, domain)
		}
	}
	return errors.New("BRICKSTOCK_DOMAIN is not set")
}

// probe waits until the app answers through the proxy on this machine.
func probe(ctx context.Context, domain string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	client := http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, "127.0.0.1:443")
		},
		// An expired certificate is no reason to go back to the old version.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // G402: only this machine
	}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+"/healthz", nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("status %s", res.Status)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the app does not answer over HTTPS: %w", err)
		case <-time.After(2 * time.Second):
		}
	}
}

func (u *updater) setVersion(version string) error {
	file := u.file(".env")
	content, err := os.ReadFile(file) //nolint:gosec // G304: fixed name
	if err != nil {
		return err
	}
	lines := slices.DeleteFunc(strings.Split(strings.TrimRight(string(content), "\n"), "\n"), func(l string) bool { return strings.HasPrefix(l, setting) })
	return writeFile(file, []byte(strings.Join(append(lines, setting+version), "\n")+"\n"), 0o600)
}

func copyFile(from, to string, mode fs.FileMode) error {
	content, err := os.ReadFile(from) //nolint:gosec // G304: names from the image that was checked
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil { //nolint:gosec // G301: no secrets
		return err
	}
	return writeFile(to, content, mode)
}

// writeFile replaces the file in one step.
func writeFile(name string, content []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // gone after the rename
	_, err = f.Write(content)
	if err := errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), name); err != nil {
		return err
	}
	return syncDir(name)
}

func remove(name string) error { return errors.Join(os.Remove(name), syncDir(name)) }

// syncDir makes a change of the name survive a power failure.
func syncDir(name string) error {
	d, err := os.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
