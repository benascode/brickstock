package app

import (
	"archive/tar"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"time"
)

const (
	databaseFile = "brickstock.db"
	endOfBackup  = "complete" // last entry: a cut off backup has none
)

// dataDirs are the folders next to the database.
var dataDirs = []string{"instructions", "images", "pictures", "catalog"}

var backupEntry = regexp.MustCompile(`^(instructions|images|pictures|catalog)/[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// Backup writes everything into a tar archive while the app is running.
func (s *Store) Backup(ctx context.Context, dir string, w io.Writer) (err error) {
	tmp, err := os.MkdirTemp(dir, ".backup-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	snapshot := filepath.Join(tmp, databaseFile)
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", snapshot); err != nil {
		return err
	}
	if err := dropSessions(ctx, snapshot); err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	// The database comes first: files that are added later are not missed.
	if err := addFile(tw, snapshot, databaseFile); err != nil {
		return err
	}
	for _, d := range dataDirs {
		files, err := os.ReadDir(filepath.Join(dir, d))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, f := range files {
			name := path.Join(d, f.Name())
			if !f.Type().IsRegular() || !backupEntry.MatchString(name) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := addFile(tw, filepath.Join(dir, d, f.Name()), name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err // a file deleted in the meantime is fine
			}
		}
	}
	if err := tw.WriteHeader(&tar.Header{Name: endOfBackup, Mode: 0o600}); err != nil {
		return err
	}
	return tw.Close()
}

// dropSessions logs everybody out in the copy: a backup must not contain
// anything that works as a login.
func dropSessions(ctx context.Context, file string) error {
	db, err := sql.Open("sqlite", file)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "PRAGMA secure_delete = 1; DELETE FROM sessions")
	return errors.Join(err, db.Close())
}

func addFile(tw *tar.Writer, file, name string) error {
	f, err := os.Open(file) //nolint:gosec // G304: files of the data folder
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: info.Size(), ModTime: info.ModTime()}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, info.Size())
	return err
}

// restore unpacks a backup into a data folder without a database. The files
// are moved into place only after the whole backup was checked.
func restore(ctx context.Context, dir string, r io.Reader) (err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	names := append([]string{databaseFile}, dataDirs...)
	for _, n := range append([]string{databaseFile + "-wal", databaseFile + "-shm", databaseFile + "-journal"}, names...) {
		if _, err := os.Lstat(filepath.Join(dir, n)); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s already contains data (%s), restore needs an empty folder", dir, n)
		}
	}
	tmp, err := os.MkdirTemp(dir, ".restore-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	if err := unpack(ctx, tmp, r); err != nil {
		return err
	}
	if err := checkDatabase(ctx, tmp); err != nil {
		return err
	}
	for i := len(names) - 1; i >= 0; i-- { // the database last
		err := os.Rename(filepath.Join(tmp, names[i]), filepath.Join(dir, names[i]))
		if err != nil && (names[i] == databaseFile || !errors.Is(err, fs.ErrNotExist)) {
			return err
		}
	}
	return nil
}

func unpack(ctx context.Context, dir string, r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("the backup is incomplete")
		}
		if err != nil {
			return fmt.Errorf("read backup: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if h.Name == endOfBackup {
			return nil
		}
		if h.Typeflag != tar.TypeReg || h.Name != databaseFile && !backupEntry.MatchString(h.Name) {
			return fmt.Errorf("unexpected entry %q, this is not a brickstock backup", h.Name)
		}
		if err := unpackFile(filepath.Join(dir, filepath.FromSlash(h.Name)), tr, h.ModTime); err != nil {
			return err
		}
	}
}

func unpackFile(file string, r io.Reader, modified time.Time) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: unpack checks the name
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Chtimes(file, modified, modified)
}

var instructionFile = regexp.MustCompile(`^[A-Z0-9]+\.pdf$`)

// hasDatabase keeps openStore from creating a new database where one is
// expected.
func hasDatabase(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, databaseFile))
	return err == nil && info.Size() > 0
}

func checkDatabase(ctx context.Context, dir string) error {
	// Check the version before openStore turns an empty database into a new one.
	header := make([]byte, 64)
	f, err := os.Open(filepath.Join(dir, databaseFile)) //nolint:gosec // G304: fixed name
	if err != nil {
		return errors.New("the backup has no database")
	}
	_, err = io.ReadFull(f, header)
	if err = errors.Join(err, f.Close()); err != nil || binary.BigEndian.Uint32(header[60:]) == 0 {
		return errors.New("the database in the backup is not from brickstock")
	}
	s, err := openStore(dir)
	if err != nil {
		return err
	}
	var result string
	err = s.db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result)
	if err == nil && result != "ok" {
		err = fmt.Errorf("the database in the backup is damaged: %s", result)
	}
	if err != nil {
		return errors.Join(err, s.Close())
	}
	rows, err := s.db.QueryContext(ctx, "SELECT file FROM instructions")
	files, err := collect(rows, err, func(r *sql.Rows, f *string) error { return r.Scan(f) })
	for _, f := range files {
		if !instructionFile.MatchString(f) { // it could point outside of the folder
			err = fmt.Errorf("unexpected file name %q in the database", f)
		}
	}
	return errors.Join(err, s.Close())
}

// cleanBackups removes what an interrupted backup or restore left behind.
func cleanBackups(dir string) error {
	var left []string
	for _, pattern := range []string{".backup-", ".restore-"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if len(e.Name()) > len(pattern) && e.Name()[:len(pattern)] == pattern {
				left = append(left, filepath.Join(dir, e.Name()))
			}
		}
	}
	var err error
	for _, l := range left {
		err = errors.Join(err, os.RemoveAll(l))
	}
	return err
}

func (s *server) backup(w http.ResponseWriter, r *http.Request, _ *User) error {
	if err := allowSlow(w); err != nil {
		return err
	}
	attachment(w, "application/x-tar", "brickstock-"+time.Now().Format("2006-01-02")+".tar")
	if err := s.store.Backup(r.Context(), s.data, w); err != nil {
		if r.Context().Err() == nil {
			slog.Error("backup failed", "error", err)
		}
		// Break the connection: the browser must not show a complete download.
		panic(http.ErrAbortHandler)
	}
	return nil
}
