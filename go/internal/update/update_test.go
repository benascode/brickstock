package update

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewest(t *testing.T) {
	tags := []string{"latest", "1.2.0", "1.10.0", "1.9.9", "2.0.0", "1.11.0-rc1", "sha256-abc", "01.99.0", "1.10"}
	for _, c := range [][3]string{
		{"1.0.0", "", "1.10.0"}, {"1.10.0", "", "1.10.0"}, {"1.0.0", "1.10.0", "1.0.0"}, {"1.0.0", "1.9.9", "1.10.0"}, {"1.12.0", "", "1.12.0"}, {"3.0.0", "", "3.0.0"},
	} {
		if got := newest(tags, c[0], c[1]); got != c[2] {
			t.Errorf("newest from %s without %q is %s, want %s", c[0], c[1], got, c[2])
		}
	}
}

// machine is a computer with version 1.0.0. The commands that contain broken fail.
type machine struct {
	*updater
	calls  []string
	broken []string
}

func write(t *testing.T, name, content string) {
	t.Helper()
	if err := copyDir(name, content); err != nil {
		t.Fatal(err)
	}
}

func copyDir(name, content string) error {
	return errors.Join(os.MkdirAll(filepath.Dir(name), 0o750), os.WriteFile(name, []byte(content), 0o600))
}

func newMachine(t *testing.T, broken ...string) *machine {
	t.Helper()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = fmt.Fprint(w, `{"token":"abc"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer abc" {
			w.WriteHeader(http.StatusUnauthorized)
		}
		_, _ = fmt.Fprint(w, `{"tags":["1.0.0","1.1.0","2.0.0","latest"]}`)
	}))
	t.Cleanup(registry.Close)
	m := &machine{broken: broken}
	m.updater = &updater{dir: t.TempDir(), units: t.TempDir(), program: t.TempDir() + "/brickstock", registry: registry.URL}
	m.probe = func(ctx context.Context, domain string) error {
		_, err := m.run(ctx, "probe", domain)
		return err
	}
	m.run = func(_ context.Context, name string, args ...string) (string, error) {
		call := name + " " + strings.Join(args, " ")
		m.calls = append(m.calls, call)
		version, err := os.ReadFile(filepath.Join(m.dir, ".env"))
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range m.broken {
			command, only, _ := strings.Cut(b, "@")
			if strings.Contains(call, command) && strings.Contains(string(version), only) {
				return "", errors.New("broken")
			}
		}
		switch {
		case strings.HasPrefix(call, "docker compose ps"):
			return "web1", nil
		case strings.HasPrefix(call, "docker inspect"):
			return "1.0.0", nil
		case strings.HasPrefix(call, "docker image inspect"):
			return image + "@sha256:123", nil
		case strings.HasPrefix(call, "docker create"):
			return "new1", nil
		case strings.HasPrefix(call, "docker cp"):
			to := args[len(args)-1]
			if strings.HasSuffix(to, "/brickstock") {
				return "", copyDir(to, "new")
			}
			return "", errors.Join(copyDir(to+"/compose.yml", "new"), copyDir(to+"/Caddyfile", "new"), copyDir(to+"/systemd/brickstock-backup.service", "new"), copyDir(to+"/compose.added.yml", "new"))
		}
		return "", nil
	}
	write(t, m.dir+"/.env", "DATABASE_PASSWORD=x\nBRICKSTOCK_VERSION=latest\nBRICKSTOCK_DOMAIN=a.example\n")
	write(t, m.dir+"/compose.yml", "old")
	write(t, m.dir+"/Caddyfile", "old")
	write(t, m.units+"/brickstock-backup.service", "old")
	return m
}

func (m *machine) check(t *testing.T, content, version string) {
	t.Helper()
	for _, f := range []string{m.dir + "/compose.yml", m.dir + "/Caddyfile", m.units + "/brickstock-backup.service"} {
		if got, _ := os.ReadFile(f); string(got) != content { //nolint:gosec // G304: test files
			t.Errorf("%s is %q, want %q", f, got, content)
		}
	}
	if _, err := os.Stat(m.dir + "/compose.added.yml"); (err == nil) != (content == "new") {
		t.Errorf("unexpected file: %v", err)
	}
	if _, err := os.Stat(m.dir + "/" + updating); err == nil {
		t.Error("the update is still marked as running")
	}
	if got, _ := os.ReadFile(m.dir + "/.env"); !strings.Contains(string(got), "DATABASE_PASSWORD=x\n") || !strings.Contains(string(got), "BRICKSTOCK_VERSION="+version+"\n") {
		t.Errorf("unexpected settings %q", got)
	}
}

func (m *machine) called(command string) bool {
	return strings.Contains(strings.Join(m.calls, "\n"), command)
}

func TestUpdate(t *testing.T) {
	m := newMachine(t)
	if err := m.update(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.check(t, "new", "1.1.0@sha256:123")
	if got, _ := os.ReadFile(m.program); string(got) != "new" {
		t.Error("the updater is not replaced")
	}
	for _, c := range []string{
		"--certificate-identity " + workflow + "@refs/tags/v1.1.0 " + image + "@sha256:123",
		"systemctl stop brickstock-heal.timer", "systemctl start brickstock-files.service\nsystemctl start brickstock-backup.service", "probe a.example", "restart caddy", "image rm " + image + ":1.0.0",
	} {
		if !m.called(c) {
			t.Errorf("%q was not called in %q", c, m.calls)
		}
	}
}

func TestNothingChangesWithoutProofOrBackup(t *testing.T) {
	for _, broken := range []string{"docker pull", "cosign", "docker cp", "brickstock-backup.service"} {
		m := newMachine(t, broken)
		if err := m.update(t.Context()); err == nil {
			t.Errorf("%s: no error", broken)
		}
		m.check(t, "old", "latest")
		if m.called("compose up") {
			t.Errorf("%s: the app was started", broken)
		}
	}
}

func TestGoBack(t *testing.T) {
	for _, broken := range []string{"compose up@1.1.0", "probe@1.1.0", "compose pull@1.1.0", "daemon-reload@1.1.0"} {
		m := newMachine(t, broken)
		if err := m.update(t.Context()); err == nil || !strings.Contains(err.Error(), "is running again") {
			t.Errorf("%s: unexpected error %v", broken, err)
		}
		m.check(t, "old", "latest")
		// Not again every night.
		m.calls = nil
		if err := m.update(t.Context()); err != nil || m.called("docker pull") {
			t.Errorf("the version is tried again: %v", err)
		}
	}
	m := newMachine(t, "compose up")
	if err := m.update(t.Context()); err == nil || !strings.Contains(err.Error(), "restore the backup") {
		t.Errorf("unexpected error %v", err)
	}
}

func TestInterrupted(t *testing.T) {
	m := newMachine(t)
	if err := errors.Join(m.extract(t.Context(), "x"), m.keep(), os.WriteFile(m.file(updating), []byte("1.1.0"), 0o600)); err != nil {
		t.Fatal(err)
	}
	write(t, m.dir+"/compose.yml", "new") // and then the power was gone
	if err := m.update(t.Context()); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("unexpected error %v", err)
	}
	m.check(t, "old", "latest")
}
