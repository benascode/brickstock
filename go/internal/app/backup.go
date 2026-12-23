package app

import (
	"archive/tar"
	"bytes"
	"context"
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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A backup is a tar archive: the version of the tables, one CSV file per
// table, the files, and an end marker. It does not depend on the version of
// PostgreSQL or on where the app runs.
const (
	backupVersion = "version"
	endOfBackup   = "complete" // last entry: a cut off backup has none
)

var (
	// backupTables are in the order of their references.
	backupTables = []string{
		"meta", "users", "locations", "catalog_sets", "elements", "sets", "instructions", "instruction_searches",
		"part_imports", "set_figs", "set_parts", "part_counts", "orders", "order_items", "unavailable_parts",
	}
	// otherTables are left out: a backup must not contain anything that works
	// as a login.
	otherTables = []string{"sessions", "login_failures", "schema_version"}
	withID      = []string{"users", "locations", "sets", "instructions", "set_parts", "orders", "order_items"}

	dataDirs    = []string{"instructions", "images", "pictures", "catalog"}
	backupEntry = regexp.MustCompile(`^(instructions|images|pictures|catalog)/[A-Za-z0-9_-][A-Za-z0-9._-]*$`)
)

func tableFile(table string) string { return "tables/" + table + ".csv" }

// Backup writes everything into a tar archive while the app is running.
func (s *Store) Backup(ctx context.Context, dir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	// The database comes first: files that are added later are not missed.
	if err := s.backupTables(ctx, tw); err != nil {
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
	if err := addData(tw, endOfBackup, nil); err != nil {
		return err
	}
	return tw.Close()
}

func (s *Store) backupTables(ctx context.Context, tw *tar.Writer) error {
	// All tables as of the same moment.
	snapshot := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	return pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		version, err := schemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		if err := addData(tw, backupVersion, []byte(strconv.Itoa(version))); err != nil {
			return err
		}
		for _, t := range backupTables {
			var data bytes.Buffer
			if _, err := tx.Conn().PgConn().CopyTo(ctx, &data, "COPY "+t+" TO STDOUT (FORMAT csv, HEADER)"); err != nil {
				return err
			}
			if err := addData(tw, tableFile(t), data.Bytes()); err != nil {
				return err
			}
		}
		return nil
	})
}

func addData(tw *tar.Writer, name string, data []byte) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: time.Now()}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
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

// Restore reads a backup into an empty installation. Nothing is changed
// unless the whole backup is good.
func (s *Store) Restore(ctx context.Context, dir string, r io.Reader) error {
	for _, d := range dataDirs {
		files, err := os.ReadDir(filepath.Join(dir, d))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if len(files) > 0 {
			return fmt.Errorf("%s already contains data (%s), restore needs an empty folder", dir, d)
		}
	}
	return s.restore(ctx, dir, r, dropEmpty)
}

// Replace is Restore for an installation in use: the backup replaces all of it.
// The state from before is kept in beforeRestore. The check runs when nobody
// else can write any more.
func (s *Store) Replace(ctx context.Context, dir string, r io.Reader, check func(pgx.Tx) error) error {
	// Left behind by a crash.
	old, err := filepath.Glob(filepath.Join(dir, ".before-*"))
	if err != nil {
		return err
	}
	for _, f := range old {
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	before, err := os.CreateTemp(dir, ".before-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(before.Name()) }() // gone after the rename
	defer before.Close()
	err = s.restore(ctx, dir, r, func(ctx context.Context, tx pgx.Tx) error {
		if err := check(tx); err != nil {
			return err
		}
		if err := errors.Join(s.Backup(ctx, dir, before), before.Sync()); err != nil {
			return err
		}
		if err := dropAll(ctx, tx); err != nil {
			return err
		}
		return notify(ctx, tx) // when everything is there: the worker may have something to do
	})
	if err != nil {
		return err
	}
	if err := os.Rename(before.Name(), filepath.Join(dir, beforeRestore)); err != nil {
		slog.ErrorContext(ctx, "cannot keep the state from before the restore", "error", err)
	}
	return nil
}

func (s *Store) restore(ctx context.Context, dir string, r io.Reader, drop func(context.Context, pgx.Tx) error) (err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".restore-*")
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if keep {
			return
		}
		if rerr := os.RemoveAll(tmp); rerr != nil { // no reason to do it all again
			slog.WarnContext(ctx, "cannot remove temporary files", "folder", tmp, "error", rerr)
		}
	}()

	swaps := &swap{dir: dir, new: filepath.Join(tmp, "new"), old: filepath.Join(tmp, "old")}
	for _, d := range []string{swaps.new, swaps.old} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return err
		}
	}
	var id string
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT pg_current_xact_id()::text").Scan(&id); err != nil {
			return err
		}
		if err := drop(ctx, tx); err != nil {
			return err
		}
		if err := unpack(ctx, tx, swaps.new, tar.NewReader(r)); err != nil {
			return err
		}
		if err := checkRestored(ctx, tx); err != nil {
			return err
		}
		if err := migrateTo(ctx, tx, len(migrations)); err != nil {
			return err
		}
		return swaps.do()
	})
	if err == nil {
		return nil
	}
	if swaps.done {
		// The connection broke at the last moment: only the database knows.
		asking, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		var status string
		if serr := s.db.QueryRow(asking, "SELECT coalesce(pg_xact_status($1::text::xid8), '')", id).Scan(&status); serr != nil || status != "aborted" && status != "committed" {
			keep = true
			return fmt.Errorf("it is not sure whether the backup was restored, the files from before are in %s: %w", swaps.old, errors.Join(err, serr))
		}
		if status == "committed" {
			return nil
		}
	}
	if uerr := swaps.undo(); uerr != nil {
		keep = true
		return fmt.Errorf("the files from before are in %s: %w", swaps.old, errors.Join(err, uerr))
	}
	return err
}

// swap exchanges the folders with files.
type swap struct {
	dir, new, old string
	undos         []func() error
	done          bool
}

func (s *swap) do() error {
	for _, d := range dataDirs {
		for _, move := range [][2]string{{filepath.Join(s.dir, d), filepath.Join(s.old, d)}, {filepath.Join(s.new, d), filepath.Join(s.dir, d)}} {
			from, to := move[0], move[1]
			if err := os.Rename(from, to); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			s.undos = append(s.undos, func() error { return os.Rename(to, from) })
		}
	}
	s.done = true
	return nil
}

func (s *swap) undo() error {
	for _, u := range slices.Backward(s.undos) {
		if err := u(); err != nil {
			return err
		}
	}
	return nil
}

// dropEmpty removes the tables of a new installation, the backup may need an
// older version of them.
func dropEmpty(ctx context.Context, tx pgx.Tx) error {
	version, err := schemaVersion(ctx, tx)
	if err != nil || version == 0 {
		return err
	}
	var used bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users) OR EXISTS (SELECT 1 FROM sets)").Scan(&used); err != nil {
		return err
	}
	if used {
		return errors.New("the database already contains data, restore needs an empty one")
	}
	return dropAll(ctx, tx)
}

func dropAll(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "DROP TABLE "+strings.Join(slices.Concat(backupTables, otherTables), ", "))
	return err
}

func unpack(ctx context.Context, tx pgx.Tx, dir string, tr *tar.Reader) error {
	h, err := tr.Next()
	if err != nil || h.Name != backupVersion || h.Size > 10 {
		return errors.Join(errors.New("this is not a brickstock backup"), err)
	}
	data, err := io.ReadAll(tr)
	if err != nil {
		return err
	}
	version, err := strconv.Atoi(string(data))
	if err != nil || version < 1 || version > len(migrations) {
		return fmt.Errorf("the backup has the unknown version %q", data)
	}
	if err := migrateTo(ctx, tx, version); err != nil {
		return err
	}
	seen := map[string]bool{}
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
			return checkTables(ctx, tx, seen)
		}
		table := slices.IndexFunc(backupTables, func(t string) bool { return h.Name == tableFile(t) })
		switch {
		case h.Typeflag != tar.TypeReg:
			return fmt.Errorf("unexpected entry %q in the backup", h.Name)
		case table >= 0:
			if seen[h.Name] {
				return fmt.Errorf("%s is there twice", h.Name)
			}
			seen[h.Name] = true
			// MATCH: the columns must have the same names.
			if _, err := tx.Conn().PgConn().CopyFrom(ctx, tr, "COPY "+backupTables[table]+" FROM STDIN (FORMAT csv, HEADER MATCH)"); err != nil {
				return fmt.Errorf("%s: %w", h.Name, err)
			}
		case backupEntry.MatchString(h.Name):
			if err := unpackFile(filepath.Join(dir, filepath.FromSlash(h.Name)), tr, h.ModTime); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected entry %q in the backup", h.Name)
		}
	}
}

// checkTables makes sure that the backup had all tables of its version.
func checkTables(ctx context.Context, tx pgx.Tx, seen map[string]bool) error {
	for _, t := range backupTables {
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", t).Scan(&exists); err != nil {
			return err
		}
		if exists && !seen[tableFile(t)] {
			return fmt.Errorf("the backup is incomplete: %s is missing", tableFile(t))
		}
	}
	return nil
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

func checkRestored(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, "SELECT file FROM instructions")
	files, err := collect(rows, err, func(r pgx.Rows, f *string) error { return r.Scan(f) })
	if err != nil {
		return err
	}
	for _, f := range files {
		if !instructionFile.MatchString(f) { // it could point outside of the folder
			return fmt.Errorf("unexpected file name %q in the backup", f)
		}
	}
	if _, err := tx.Exec(ctx, "DELETE FROM meta WHERE key = 'setup_code'"); err != nil {
		return err
	}
	// New rows continue after the restored ones.
	for _, t := range withID {
		if _, err := tx.Exec(ctx, "SELECT setval(pg_get_serial_sequence('"+t+"', 'id'), coalesce(max(id), 0) + 1, false) FROM "+t); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) backup(w http.ResponseWriter, r *http.Request, _ *User) error {
	if err := allowSlow(w); err != nil {
		return err
	}
	attachment(w, "application/x-tar", "brickstock-"+time.Now().Format("2006-01-02")+".tar")
	if err := s.store.Backup(r.Context(), s.data, w); err != nil {
		if r.Context().Err() == nil {
			slog.ErrorContext(r.Context(), "backup failed", "error", err)
		}
		// Break the connection: the browser must not show a complete download.
		panic(http.ErrAbortHandler)
	}
	return nil
}

// beforeRestore is a backup of everything that a restore has replaced.
const beforeRestore = "before-restore.tar"

func (s *server) previousBackup(w http.ResponseWriter, r *http.Request, _ *User) error {
	f, err := os.Open(filepath.Join(s.data, beforeRestore))
	if errors.Is(err, fs.ErrNotExist) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := allowSlow(w); err != nil {
		return err
	}
	attachment(w, "application/x-tar", "brickstock-"+info.ModTime().Format("2006-01-02")+"-before-restore.tar")
	http.ServeContent(w, r, "", info.ModTime(), f)
	return nil
}

// receiveBackup reads a form with a text field and a file after it. The check of the
// text comes before the file is read.
func (s *server) receiveBackup(w http.ResponseWriter, r *http.Request, field string, check func(string) error) (*os.File, error) {
	incomplete := badRequest("Das Formular ist unvollständig.")
	if err := allowSlow(w); err != nil {
		return nil, err
	}
	form, err := r.MultipartReader()
	if err != nil {
		return nil, incomplete
	}
	part, err := form.NextPart()
	if err != nil || part.FormName() != field {
		return nil, incomplete
	}
	text, err := io.ReadAll(io.LimitReader(part, 1000))
	if err != nil {
		return nil, incomplete
	}
	if err := check(string(text)); err != nil {
		return nil, err
	}
	if part, err = form.NextPart(); err != nil || part.FormName() != "file" || part.FileName() == "" {
		return nil, badRequest("Wähle eine Backup-Datei.")
	}
	if err := os.MkdirAll(s.data, 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(s.data, ".upload-*")
	if err != nil {
		return nil, err
	}
	// Without a name the file disappears by itself, even after a crash.
	if err := os.Remove(f.Name()); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	_, err = io.Copy(f, part)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		err = userError{http.StatusRequestEntityTooLarge, "Die Datei ist zu gross. Erlaubt sind 20 GB."}
	case errors.Is(err, io.ErrUnexpectedEOF):
		err = badRequest("Der Upload wurde unterbrochen.")
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func (s *server) replace(w http.ResponseWriter, r *http.Request, f *os.File, check func(pgx.Tx) error) error {
	// Leaving the page must not stop it halfway.
	ctx := context.WithoutCancel(r.Context())
	err := s.store.Replace(ctx, s.data, f, check)
	var ue userError
	if errors.As(err, &ue) {
		return ue
	}
	if err != nil {
		slog.ErrorContext(ctx, "restore failed", "error", err)
		return badRequest("Das Backup liess sich nicht einspielen. Details stehen im Log.")
	}
	slog.InfoContext(ctx, "backup restored")
	code, err := s.store.SetupCode(ctx)
	if err != nil {
		slog.WarnContext(ctx, "cannot look for accounts", "error", err)
	}
	if code != "" {
		localLog.Info("no accounts in the backup: enter this setup code", "code", code)
		return redirect(w, r, "/setup")
	}
	return s.render(w, r, nil, http.StatusOK, "restored", "Backup eingespielt", nil)
}

func (s *server) restoreBackup(w http.ResponseWriter, r *http.Request, u *User) error {
	f, err := s.receiveBackup(w, r, "current", func(password string) error {
		_, err := s.confirm(r, u, password)
		return err
	})
	if err != nil {
		return err
	}
	defer f.Close()
	slog.WarnContext(r.Context(), "restoring a backup", "by", u.ID)
	// Again: the rights may be gone since the upload began.
	return s.replace(w, r, f, func(tx pgx.Tx) error {
		return allowedIf(r.Context(), tx, "SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND role = $2)", u.ID, roleAdmin)
	})
}

func allowedIf(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	var ok bool
	if err := tx.QueryRow(ctx, sql, args...).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return userError{http.StatusForbidden, "Dafür fehlt dir die Berechtigung."}
	}
	return nil
}

// setupRestore starts a new installation with a backup.
func (s *server) setupRestore(w http.ResponseWriter, r *http.Request, _ *User) error {
	if want, err := s.store.SetupCode(r.Context()); err != nil {
		return err
	} else if want == "" { // there is an account
		return redirect(w, r, "/login")
	}
	f, err := s.receiveBackup(w, r, "code", func(code string) error { return s.checkSetupCode(r, code) })
	if err != nil {
		return err
	}
	defer f.Close()
	// Again: somebody may have set it up during the upload.
	return s.replace(w, r, f, func(tx pgx.Tx) error {
		return allowedIf(r.Context(), tx, "SELECT NOT EXISTS (SELECT 1 FROM users)")
	})
}
