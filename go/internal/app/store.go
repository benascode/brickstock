package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// migrations run in order, each one once. Never change a released entry,
// append a new one.
var migrations = []string{`
-- AUTOINCREMENT: an old browser tab must never hit a new row with a reused ID.
-- name_key is the name in lower case: NOCASE knows ASCII letters only.
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT;
CREATE TABLE users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	name          TEXT NOT NULL,
	name_key      TEXT NOT NULL UNIQUE,
	role          TEXT NOT NULL CHECK (role IN ('admin', 'editor', 'viewer')),
	password_hash TEXT NOT NULL
) STRICT;
CREATE TABLE sessions (
	token_hash TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
) STRICT;
CREATE INDEX sessions_user ON sessions (user_id);
CREATE TABLE locations (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	name     TEXT NOT NULL,
	name_key TEXT NOT NULL UNIQUE
) STRICT;
CREATE TABLE catalog_sets (
	set_num   TEXT PRIMARY KEY,
	name      TEXT NOT NULL,
	year      INTEGER NOT NULL,
	theme     TEXT NOT NULL,
	num_parts INTEGER NOT NULL,
	img_url   TEXT NOT NULL
) STRICT;
-- One row per physical set. The catalog data is copied, so a set stays
-- complete even if it disappears from the catalog.
CREATE TABLE sets (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	set_num     TEXT NOT NULL,
	name        TEXT NOT NULL,
	year        INTEGER NOT NULL,
	theme       TEXT NOT NULL,
	num_parts   INTEGER NOT NULL,
	img_url     TEXT NOT NULL,
	location_id INTEGER REFERENCES locations (id) ON DELETE RESTRICT,
	condition   TEXT NOT NULL CHECK (condition IN ('sealed', 'built', 'disassembled')),
	notes       TEXT NOT NULL DEFAULT '',
	added_at    INTEGER NOT NULL
) STRICT;
CREATE INDEX sets_num ON sets (set_num);
CREATE INDEX sets_location ON sets (location_id);
`, `
-- Instructions belong to the set number: all copies of a set share them, and
-- they stay when the last copy leaves the inventory.
CREATE TABLE instructions (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	set_num    TEXT NOT NULL,
	title      TEXT NOT NULL,
	extra      INTEGER NOT NULL, -- 1: a booklet that does not show how to build the set
	source_url TEXT NOT NULL,
	file       TEXT NOT NULL,
	size       INTEGER NOT NULL
) STRICT;
CREATE INDEX instructions_set ON instructions (set_num);
CREATE UNIQUE INDEX instructions_source ON instructions (set_num, source_url) WHERE source_url <> '';
CREATE TABLE instruction_searches (
	set_num    TEXT PRIMARY KEY,
	state      TEXT NOT NULL CHECK (state IN ('pending', 'done', 'none', 'failed')),
	checked_at INTEGER NOT NULL
) STRICT;
`, `
-- Part lists belong to the set number, counts to the physical set.
CREATE TABLE part_imports (set_num TEXT PRIMARY KEY, imported_at INTEGER NOT NULL) STRICT;
CREATE TABLE set_figs (
	set_num  TEXT NOT NULL,
	fig_num  TEXT NOT NULL,
	name     TEXT NOT NULL,
	img_url  TEXT NOT NULL,
	quantity INTEGER NOT NULL,
	PRIMARY KEY (set_num, fig_num)
) STRICT;
CREATE TABLE set_parts (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	set_num  TEXT NOT NULL,
	fig_num  TEXT NOT NULL, -- empty: not part of a minifigure
	part_num TEXT NOT NULL,
	color_id TEXT NOT NULL,
	name     TEXT NOT NULL,
	color    TEXT NOT NULL,
	rgb      TEXT NOT NULL,
	img_url  TEXT NOT NULL,
	quantity INTEGER NOT NULL, -- for all copies of the minifigure together
	UNIQUE (set_num, fig_num, part_num, color_id)
) STRICT;
CREATE TABLE part_counts (
	set_id  INTEGER NOT NULL REFERENCES sets (id) ON DELETE CASCADE,
	part_id INTEGER NOT NULL REFERENCES set_parts (id),
	found   INTEGER NOT NULL CHECK (found >= 0),
	PRIMARY KEY (set_id, part_id)
) STRICT, WITHOUT ROWID;
`, `
CREATE TABLE orders (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	supplier   TEXT NOT NULL CHECK (supplier IN ('lego', 'bricklink')),
	created_at INTEGER NOT NULL
) STRICT;
CREATE TABLE order_items (
	id         INTEGER PRIMARY KEY,
	order_id   INTEGER NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
	set_id     INTEGER NOT NULL REFERENCES sets (id) ON DELETE CASCADE,
	part_id    INTEGER NOT NULL REFERENCES set_parts (id),
	element_id TEXT NOT NULL,
	list       INTEGER NOT NULL, -- number of the file for LEGO, it must not change later
	quantity   INTEGER NOT NULL CHECK (quantity > 0),
	received   INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX order_items_order ON order_items (order_id);
CREATE INDEX order_items_part ON order_items (set_id, part_id);
CREATE INDEX set_parts_position ON set_parts (part_num || ':' || color_id);
-- Parts that LEGO has refused. They are ordered at BrickLink instead.
CREATE TABLE unavailable_parts (
	part_num TEXT NOT NULL,
	color_id TEXT NOT NULL,
	PRIMARY KEY (part_num, color_id)
) STRICT;
`}

var (
	errNotFound  = errors.New("not found")
	errDuplicate = errors.New("already exists")
	errInUse     = errors.New("still in use")
	errLastAdmin = errors.New("last admin")
	errSetupDone = errors.New("setup already done")
)

// Store is the SQLite database.
type Store struct{ db *sql.DB }

func openStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(dir, databaseFile))
	if err != nil {
		return nil, err
	}
	q := url.Values{"_txlock": {"immediate"}, "_pragma": {
		"busy_timeout(10000)", "journal_mode(WAL)", "foreign_keys(1)", "synchronous(NORMAL)",
	}}
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	s := &Store{db}
	if err := s.migrate(context.Background()); err != nil {
		return nil, errors.Join(fmt.Errorf("open database %s: %w", path, err), db.Close())
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version < 0 || version > len(migrations) {
			return fmt.Errorf("the database (version %d) is not from this or an older brickstock", version)
		}
		for _, m := range migrations[version:] {
			if _, err := tx.ExecContext(ctx, m); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(migrations)))
		return err
	})
}

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// dbError turns constraint violations into errors the user can act on.
func dbError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() {
		case sqlite3.SQLITE_CONSTRAINT_UNIQUE:
			return errDuplicate
		case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY, sqlite3.SQLITE_CONSTRAINT_TRIGGER:
			return errInUse
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errNotFound
	}
	return err
}

// changed reports errNotFound if a statement did not touch any row.
func changed(res sql.Result, err error) error {
	if err != nil {
		return dbError(err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errNotFound
	}
	return nil
}

func collect[T any](rows *sql.Rows, err error, scan func(*sql.Rows, *T) error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []T
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

func (s *Store) meta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// Location is a place where sets are kept.
type Location struct {
	ID    int64
	Name  string
	Count int
}

// Locations returns all locations with the number of sets in each.
func (s *Store) Locations(ctx context.Context) ([]Location, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT l.id, l.name, count(s.id) FROM locations l
		LEFT JOIN sets s ON s.location_id = l.id GROUP BY l.id ORDER BY l.name_key`)
	return collect(rows, err, func(r *sql.Rows, l *Location) error { return r.Scan(&l.ID, &l.Name, &l.Count) })
}

// nameKey makes names unique regardless of upper and lower case.
func nameKey(name string) string { return strings.ToLower(name) }

// AddLocation creates a location.
func (s *Store) AddLocation(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO locations (name, name_key) VALUES (?, ?)", name, nameKey(name))
	return dbError(err)
}

// RenameLocation renames a location.
func (s *Store) RenameLocation(ctx context.Context, id int64, name string) error {
	return changed(s.db.ExecContext(ctx, "UPDATE locations SET name = ?, name_key = ? WHERE id = ?", name, nameKey(name), id))
}

// DeleteLocation deletes a location after moving its sets to moveTo. Without
// moveTo it fails with errInUse if there are sets left.
func (s *Store) DeleteLocation(ctx context.Context, id, moveTo int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if moveTo != 0 && moveTo != id {
			if _, err := tx.ExecContext(ctx, "UPDATE sets SET location_id = ? WHERE location_id = ?", moveTo, id); err != nil {
				return dbError(err)
			}
		}
		return changed(tx.ExecContext(ctx, "DELETE FROM locations WHERE id = ?", id))
	})
}

// CatalogSet is a set as published.
type CatalogSet struct {
	SetNum, Name, Theme, ImgURL string
	Year, NumParts              int
}

// Number is the number printed on the box. The catalog adds a version (-1).
func (c CatalogSet) Number() string { return strings.TrimSuffix(c.SetNum, "-1") }

// Set is a physical set in the inventory.
type Set struct {
	CatalogSet
	ID              int64
	LocationID      int64 // 0: no location
	Location        string
	Condition       string
	Notes           string
	AddedAt         time.Time
	HasInstructions bool
	Missing         int // pieces known to be missing
}

// URL returns the address of the page of the set.
func (s Set) URL() string { return "/sets/" + strconv.FormatInt(s.ID, 10) }

func contains(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

// SearchCatalog finds sets by number or name, exact numbers first.
func (s *Store) SearchCatalog(ctx context.Context, q string, limit int) ([]CatalogSet, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT set_num, name, year, theme, num_parts, img_url FROM catalog_sets
		WHERE set_num LIKE ?1 ESCAPE '\' OR name LIKE ?1 ESCAPE '\'
		ORDER BY set_num COLLATE NOCASE IN (?2, ?2 || '-1') DESC, year DESC, set_num LIMIT ?3`, contains(q), q, limit)
	return collect(rows, err, func(r *sql.Rows, c *CatalogSet) error {
		return r.Scan(&c.SetNum, &c.Name, &c.Year, &c.Theme, &c.NumParts, &c.ImgURL)
	})
}

// CatalogSet returns one set of the catalog.
func (s *Store) CatalogSet(ctx context.Context, setNum string) (c CatalogSet, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT set_num, name, year, theme, num_parts, img_url
		FROM catalog_sets WHERE set_num = ?`, setNum).Scan(&c.SetNum, &c.Name, &c.Year, &c.Theme, &c.NumParts, &c.ImgURL)
	return c, dbError(err)
}

const selectSets = `SELECT s.id, s.set_num, s.name, s.year, s.theme, s.num_parts, s.img_url,
	coalesce(s.location_id, 0), coalesce(l.name, ''), s.condition, s.notes, s.added_at,
	EXISTS (SELECT 1 FROM instructions i WHERE i.set_num = s.set_num AND NOT i.extra),
	(SELECT coalesce(sum(p.quantity - c.found), 0) FROM part_counts c JOIN set_parts p ON p.id = c.part_id WHERE c.set_id = s.id)
	FROM sets s LEFT JOIN locations l ON l.id = s.location_id `

func scanSet(scan func(...any) error, v *Set) error {
	var added int64
	err := scan(&v.ID, &v.SetNum, &v.Name, &v.Year, &v.Theme, &v.NumParts, &v.ImgURL,
		&v.LocationID, &v.Location, &v.Condition, &v.Notes, &added, &v.HasInstructions, &v.Missing)
	v.AddedAt = time.Unix(added, 0)
	return err
}

// Filter narrows the list of sets. Zero values match everything.
type Filter struct {
	Query      string
	LocationID int64 // -1: sets without a location
	Condition  string
	Incomplete bool // only sets without instructions
	Missing    bool // only sets with missing parts
}

// Sets lists the inventory.
func (s *Store) Sets(ctx context.Context, f Filter) ([]Set, error) {
	rows, err := s.db.QueryContext(ctx, selectSets+`
		WHERE (?1 = '' OR s.set_num LIKE ?2 ESCAPE '\' OR s.name LIKE ?2 ESCAPE '\'
			OR s.theme LIKE ?2 ESCAPE '\' OR s.notes LIKE ?2 ESCAPE '\')
		AND (?3 = 0 OR s.location_id = ?3 OR (?3 = -1 AND s.location_id IS NULL))
		AND (?4 = '' OR s.condition = ?4)
		AND (NOT ?5 OR NOT EXISTS (SELECT 1 FROM instructions i WHERE i.set_num = s.set_num AND NOT i.extra))
		AND (NOT ?6 OR EXISTS (SELECT 1 FROM part_counts c JOIN set_parts p ON p.id = c.part_id
			WHERE c.set_id = s.id AND c.found < p.quantity))
		ORDER BY s.name COLLATE NOCASE, s.id`, f.Query, contains(f.Query), f.LocationID, f.Condition, f.Incomplete, f.Missing)
	return collect(rows, err, func(r *sql.Rows, v *Set) error { return scanSet(r.Scan, v) })
}

// Set returns one set of the inventory.
func (s *Store) Set(ctx context.Context, id int64) (v Set, err error) {
	err = scanSet(s.db.QueryRowContext(ctx, selectSets+"WHERE s.id = ?", id).Scan, &v)
	return v, dbError(err)
}

func nullID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }

// AddSet adds a physical set and returns its ID.
func (s *Store) AddSet(ctx context.Context, v Set) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO sets
		(set_num, name, year, theme, num_parts, img_url, location_id, condition, notes, added_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, v.SetNum, v.Name, v.Year, v.Theme, v.NumParts, v.ImgURL,
		nullID(v.LocationID), v.Condition, v.Notes, time.Now().Unix())
	if err != nil {
		return 0, dbError(err)
	}
	return res.LastInsertId()
}

// UpdateSet changes location, condition and notes.
func (s *Store) UpdateSet(ctx context.Context, v Set) error {
	return changed(s.db.ExecContext(ctx, "UPDATE sets SET location_id = ?, condition = ?, notes = ? WHERE id = ?",
		nullID(v.LocationID), v.Condition, v.Notes, v.ID))
}

// DeleteSet removes a set from the inventory.
func (s *Store) DeleteSet(ctx context.Context, id int64) error {
	return changed(s.db.ExecContext(ctx, "DELETE FROM sets WHERE id = ?", id))
}
