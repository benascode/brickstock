package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// migrations run in order, each one once. Never change a released entry,
// append a new one. New tables also belong into backupTables or otherTables.
var migrations = []string{`
CREATE TABLE meta (key text PRIMARY KEY, value text NOT NULL);
-- name_key is the name in lower case.
CREATE TABLE users (
	id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	name          text NOT NULL,
	name_key      text NOT NULL UNIQUE,
	role          text NOT NULL CHECK (role IN ('admin', 'editor', 'viewer')),
	password_hash text NOT NULL
);
CREATE TABLE sessions (
	token_hash text PRIMARY KEY,
	user_id    bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_user ON sessions (user_id);
-- Wrong passwords. The names are hashed: people type passwords there too.
CREATE UNLOGGED TABLE login_failures (
	name_hash bytea PRIMARY KEY,
	failures  integer NOT NULL,
	last_at   timestamptz NOT NULL
);
CREATE TABLE locations (
	id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	name     text NOT NULL,
	name_key text NOT NULL UNIQUE
);

-- The catalog is a copy of public data and replaced as a whole.
CREATE TABLE catalog_sets (
	set_num   text PRIMARY KEY,
	name      text NOT NULL,
	year      integer NOT NULL,
	theme     text NOT NULL,
	num_parts integer NOT NULL,
	img_url   text NOT NULL
);
-- The newest number that LEGO uses for a part in a color.
CREATE TABLE elements (
	part_num   text NOT NULL,
	color_id   text NOT NULL,
	element_id text NOT NULL,
	PRIMARY KEY (part_num, color_id)
);

-- One row per physical set. The catalog data is copied, so a set stays
-- complete even if it disappears from the catalog.
CREATE TABLE sets (
	id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	set_num     text NOT NULL,
	name        text NOT NULL,
	year        integer NOT NULL,
	theme       text NOT NULL,
	num_parts   integer NOT NULL,
	img_url     text NOT NULL,
	location_id bigint REFERENCES locations (id) ON DELETE RESTRICT,
	condition   text NOT NULL CHECK (condition IN ('sealed', 'built', 'disassembled')),
	notes       text NOT NULL DEFAULT '',
	added_at    timestamptz NOT NULL
);
CREATE INDEX sets_num ON sets (set_num);
CREATE INDEX sets_location ON sets (location_id);

-- Instructions belong to the set number: all copies of a set share them, and
-- they stay when the last copy leaves the inventory.
CREATE TABLE instructions (
	id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	set_num    text NOT NULL,
	title      text NOT NULL,
	extra      boolean NOT NULL, -- a booklet that does not show how to build the set
	source_url text NOT NULL,
	file       text NOT NULL,
	size       bigint NOT NULL
);
CREATE INDEX instructions_set ON instructions (set_num);
CREATE UNIQUE INDEX instructions_source ON instructions (set_num, source_url) WHERE source_url <> '';
CREATE TABLE instruction_searches (
	set_num    text PRIMARY KEY,
	state      text NOT NULL CHECK (state IN ('pending', 'done', 'none', 'failed')),
	checked_at timestamptz NOT NULL
);

-- Part lists belong to the set number, counts to the physical set.
CREATE TABLE part_imports (set_num text PRIMARY KEY, imported_at timestamptz NOT NULL);
CREATE TABLE set_figs (
	set_num  text NOT NULL,
	fig_num  text NOT NULL,
	name     text NOT NULL,
	img_url  text NOT NULL,
	quantity integer NOT NULL,
	PRIMARY KEY (set_num, fig_num)
);
CREATE TABLE set_parts (
	id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	set_num  text NOT NULL,
	fig_num  text NOT NULL, -- empty: not part of a minifigure
	part_num text NOT NULL,
	color_id text NOT NULL,
	name     text NOT NULL,
	color    text NOT NULL,
	rgb      text NOT NULL,
	img_url  text NOT NULL,
	quantity integer NOT NULL, -- for all copies of the minifigure together
	UNIQUE (set_num, fig_num, part_num, color_id)
);
CREATE INDEX set_parts_position ON set_parts ((part_num || ':' || color_id));
CREATE TABLE part_counts (
	set_id  bigint NOT NULL REFERENCES sets (id) ON DELETE CASCADE,
	part_id bigint NOT NULL REFERENCES set_parts (id),
	found   integer NOT NULL CHECK (found >= 0),
	PRIMARY KEY (set_id, part_id)
);

CREATE TABLE orders (
	id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	supplier   text NOT NULL CHECK (supplier IN ('lego', 'bricklink')),
	created_at timestamptz NOT NULL
);
CREATE TABLE order_items (
	id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	order_id   bigint NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
	set_id     bigint NOT NULL REFERENCES sets (id) ON DELETE CASCADE,
	part_id    bigint NOT NULL REFERENCES set_parts (id),
	element_id text NOT NULL,
	list       integer NOT NULL, -- number of the file for LEGO, it must not change later
	quantity   integer NOT NULL CHECK (quantity > 0),
	received   boolean NOT NULL DEFAULT false
);
CREATE INDEX order_items_order ON order_items (order_id);
CREATE INDEX order_items_part ON order_items (set_id, part_id);
-- Parts that LEGO has refused. They are ordered at BrickLink instead.
CREATE TABLE unavailable_parts (
	part_num text NOT NULL,
	color_id text NOT NULL,
	PRIMARY KEY (part_num, color_id)
);
`, `
-- Language of the pages, empty: as the browser asks.
ALTER TABLE users ADD COLUMN language text NOT NULL DEFAULT '' CHECK (language IN ('', 'de', 'en'));
`, `
-- German name, empty: there is none, NULL: not looked up yet.
ALTER TABLE sets ADD COLUMN name_de text;
`, `
-- The texts of the app are in English now, German is a translation.
UPDATE instructions SET title = replace(replace(title, 'Bauanleitung', 'Building instructions'), 'Zusatzheft', 'Extra booklet')
	WHERE source_url <> '';
UPDATE instructions SET title = 'Own file' WHERE title = 'Eigene Datei';
`}

var (
	errNotFound  = errors.New("not found")
	errDuplicate = errors.New("already exists")
	errInUse     = errors.New("still in use")
	errOwned     = errors.New("already in the inventory")
	errCounted   = errors.New("counted by somebody else")
	errLastAdmin = errors.New("last admin")
	errSetupDone = errors.New("setup already done")
)

// Keys of the advisory locks.
const (
	writeLock  = 0x627269636b01 // held by transactions that write
	workerLock = 0x627269636b02 // held by the worker, there is only one
)

// Store is the PostgreSQL database.
type Store struct{ db *pgxpool.Pool }

// openStore connects to the database. An empty url means the standard PG*
// environment variables. After a reboot the database may need a moment.
func openStore(ctx context.Context, url string) (*Store, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	// Backups must not depend on the settings of the server.
	config.ConnConfig.RuntimeParams["datestyle"] = "ISO, MDY"
	config.ConnConfig.RuntimeParams["timezone"] = "UTC"
	config.ConnConfig.Tracer = otelpgx.NewTracer()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		if err = pool.Ping(ctx); err == nil {
			return &Store{pool}, nil
		}
		select {
		case <-ctx.Done():
			pool.Close()
			return nil, fmt.Errorf("connect to the database: %w", err)
		case <-time.After(time.Second):
		}
	}
}

// Close closes all connections.
func (s *Store) Close() { s.db.Close() }

// Migrate brings the tables to the current version.
func (s *Store) Migrate(ctx context.Context) error {
	return s.tx(ctx, func(tx pgx.Tx) error { return migrateTo(ctx, tx, len(migrations)) })
}

func migrateTo(ctx context.Context, tx pgx.Tx, target int) error {
	version, err := schemaVersion(ctx, tx)
	if err != nil {
		return err
	}
	if version < 0 || version > target {
		return fmt.Errorf("the database (version %d) belongs to a newer brickstock", version)
	}
	if version == 0 {
		if _, err := tx.Exec(ctx, "CREATE TABLE schema_version AS SELECT 0 AS version"); err != nil {
			return err
		}
	}
	for _, m := range migrations[version:target] {
		if _, err := tx.Exec(ctx, m); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, "UPDATE schema_version SET version = $1", target)
	return err
}

// schemaVersion returns 0 for an empty database.
func schemaVersion(ctx context.Context, q querier) (version int, err error) {
	var exists bool
	if err := q.QueryRow(ctx, "SELECT to_regclass('schema_version') IS NOT NULL").Scan(&exists); err != nil || !exists {
		return 0, err
	}
	err = q.QueryRow(ctx, "SELECT version FROM schema_version").Scan(&version)
	return version, err
}

// checkVersion fails unless the tables fit to this program.
func (s *Store) checkVersion(ctx context.Context) error {
	version, err := schemaVersion(ctx, s.db)
	if err == nil && version != len(migrations) {
		err = fmt.Errorf("the database has version %d, want %d: run \"brickstock migrate\" of the same release first", version, len(migrations))
	}
	return err
}

// querier is a connection pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// tx runs f in a transaction. They run one after the other, so f can rely on
// what it has read. A family does not write enough to notice.
func (s *Store) tx(ctx context.Context, f func(pgx.Tx) error) error {
	// With another level the lock would come after the snapshot.
	level := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	return pgx.BeginTxFunc(ctx, s.db, level, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", writeLock); err != nil {
			return err
		}
		return f(tx)
	})
}

// exec runs one statement like tx: it must not slip into the middle of a
// transaction that relies on what it has read.
func (s *Store) exec(ctx context.Context, sql string, args ...any) (tag pgconn.CommandTag, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		tag, err = tx.Exec(ctx, sql, args...)
		return err
	})
	return tag, err
}

// notifyChannel wakes the worker.
const notifyChannel = "brickstock"

// notify tells the worker that there is something to do, as soon as the
// transaction is committed.
func notify(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT pg_notify($1, '')", notifyChannel)
	return err
}

// CleanUp removes what has expired.
func (s *Store) CleanUp(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM sessions WHERE expires_at < now()"); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, "DELETE FROM login_failures WHERE last_at < now() - $1::interval", lockTime)
	return err
}

// dbError turns constraint violations into errors the user can act on.
func dbError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "23505": // unique_violation
			return errDuplicate
		case "23503", "23001": // foreign_key_violation, restrict_violation
			return errInUse
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	return err
}

// invalidText reports whether the database refused a text: it accepts neither
// broken UTF-8 nor zero bytes.
func invalidText(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "22021"
}

// changed reports errNotFound if a statement did not touch any row.
func changed(tag pgconn.CommandTag, err error) error {
	if err != nil {
		return dbError(err)
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	return nil
}

func collect[T any](rows pgx.Rows, err error, scan func(pgx.Rows, *T) error) ([]T, error) {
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
	return readMeta(ctx, s.db, key)
}

func readMeta(ctx context.Context, q querier, key string) (string, error) {
	var v string
	err := q.QueryRow(ctx, "SELECT value FROM meta WHERE key = $1", key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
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
	rows, err := s.db.Query(ctx, `SELECT l.id, l.name, count(s.id) FROM locations l
		LEFT JOIN sets s ON s.location_id = l.id GROUP BY l.id ORDER BY l.name_key COLLATE "de-x-icu"`)
	return collect(rows, err, func(r pgx.Rows, l *Location) error { return r.Scan(&l.ID, &l.Name, &l.Count) })
}

// nameKey makes names unique regardless of upper and lower case.
func nameKey(name string) string { return strings.ToLower(name) }

// AddLocation creates a location.
func (s *Store) AddLocation(ctx context.Context, name string) error {
	_, err := s.exec(ctx, "INSERT INTO locations (name, name_key) VALUES ($1, $2)", name, nameKey(name))
	return dbError(err)
}

// RenameLocation renames a location.
func (s *Store) RenameLocation(ctx context.Context, id int64, name string) error {
	return changed(s.exec(ctx, "UPDATE locations SET name = $1, name_key = $2 WHERE id = $3", name, nameKey(name), id))
}

// DeleteLocation deletes a location after moving its sets to moveTo. Without
// moveTo it fails with errInUse if there are sets left.
func (s *Store) DeleteLocation(ctx context.Context, id, moveTo int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if moveTo != 0 && moveTo != id {
			if _, err := tx.Exec(ctx, "UPDATE sets SET location_id = $1 WHERE location_id = $2", moveTo, id); err != nil {
				return dbError(err)
			}
		}
		return changed(tx.Exec(ctx, "DELETE FROM locations WHERE id = $1", id))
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
	Counted, Total  int // pieces in the part list
}

// URL returns the address of the page of the set.
func (s Set) URL() string { return "/sets/" + strconv.FormatInt(s.ID, 10) }

func contains(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

// SearchCatalog finds sets by number or name, exact numbers first.
func (s *Store) SearchCatalog(ctx context.Context, q string, limit int) ([]CatalogSet, error) {
	rows, err := s.db.Query(ctx, `SELECT set_num, name, year, theme, num_parts, img_url FROM catalog_sets
		WHERE set_num ILIKE $1 OR name ILIKE $1
		ORDER BY lower(set_num) IN (lower($2), lower($2) || '-1') DESC, year DESC, set_num LIMIT $3`, contains(q), q, limit)
	return collect(rows, err, func(r pgx.Rows, c *CatalogSet) error {
		return r.Scan(&c.SetNum, &c.Name, &c.Year, &c.Theme, &c.NumParts, &c.ImgURL)
	})
}

// CatalogSet returns one set of the catalog.
func (s *Store) CatalogSet(ctx context.Context, setNum string) (c CatalogSet, err error) {
	err = s.db.QueryRow(ctx, `SELECT set_num, name, year, theme, num_parts, img_url
		FROM catalog_sets WHERE set_num = $1`, setNum).Scan(&c.SetNum, &c.Name, &c.Year, &c.Theme, &c.NumParts, &c.ImgURL)
	return c, dbError(err)
}

func selectSets(ctx context.Context) string {
	return `SELECT s.id, s.set_num, ` + setName(ctx) + `, s.year, s.theme, s.num_parts, s.img_url,
	coalesce(s.location_id, 0), coalesce(l.name, ''), s.condition, s.notes, s.added_at,
	EXISTS (SELECT 1 FROM instructions i WHERE i.set_num = s.set_num AND NOT i.extra),
	(SELECT coalesce(sum(p.quantity - c.found), 0) FROM part_counts c JOIN set_parts p ON p.id = c.part_id WHERE c.set_id = s.id),
	(SELECT coalesce(sum(p.quantity), 0) FROM part_counts c JOIN set_parts p ON p.id = c.part_id WHERE c.set_id = s.id),
	(SELECT coalesce(sum(p.quantity), 0) FROM set_parts p WHERE p.set_num = s.set_num)
	FROM sets s LEFT JOIN locations l ON l.id = s.location_id `
}

func scanSet(scan func(...any) error, v *Set) error {
	return scan(&v.ID, &v.SetNum, &v.Name, &v.Year, &v.Theme, &v.NumParts, &v.ImgURL,
		&v.LocationID, &v.Location, &v.Condition, &v.Notes, &v.AddedAt, &v.HasInstructions, &v.Missing, &v.Counted, &v.Total)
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
	rows, err := s.db.Query(ctx, selectSets(ctx)+`
		WHERE ($1 = '' OR s.set_num ILIKE $2 OR s.name ILIKE $2 OR s.name_de ILIKE $2
			OR s.theme ILIKE $2 OR string_to_array(s.theme, ' / ') && $7 OR s.notes ILIKE $2)
		AND ($3::bigint = 0 OR s.location_id = $3 OR ($3 = -1 AND s.location_id IS NULL))
		AND ($4 = '' OR s.condition = $4)
		AND (NOT $5::boolean OR NOT EXISTS (SELECT 1 FROM instructions i WHERE i.set_num = s.set_num AND NOT i.extra))
		AND (NOT $6::boolean OR EXISTS (SELECT 1 FROM part_counts c JOIN set_parts p ON p.id = c.part_id
			WHERE c.set_id = s.id AND c.found < p.quantity))
		ORDER BY `+setName(ctx)+` COLLATE "de-x-icu", s.id`, f.Query, contains(f.Query), f.LocationID, f.Condition, f.Incomplete, f.Missing, themesLike(f.Query))
	return collect(rows, err, func(r pgx.Rows, v *Set) error { return scanSet(r.Scan, v) })
}

// Set returns one set of the inventory.
func (s *Store) Set(ctx context.Context, id int64) (v Set, err error) {
	err = scanSet(s.db.QueryRow(ctx, selectSets(ctx)+"WHERE s.id = $1", id).Scan, &v)
	return v, dbError(err)
}

func nullID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

// ownedSets returns the inventory number of each of the sets that is there.
func ownedSets(ctx context.Context, q querier, setNums ...string) (map[string]int64, error) {
	rows, err := q.Query(ctx, "SELECT set_num, min(id) FROM sets WHERE set_num = ANY($1) GROUP BY set_num", setNums)
	if err != nil {
		return nil, err
	}
	owned := map[string]int64{}
	var num string
	var id int64
	_, err = pgx.ForEachRow(rows, []any{&num, &id}, func() error {
		owned[num] = id
		return nil
	})
	return owned, err
}

// AddSet adds a physical set and returns its ID. Every set can be there only
// once: errOwned. Older versions allowed more, these stay.
func (s *Store) AddSet(ctx context.Context, v Set) (id int64, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error { // one after the other
		owned, err := ownedSets(ctx, tx, v.SetNum)
		if err != nil {
			return err
		}
		if len(owned) > 0 {
			return errOwned
		}
		if err := tx.QueryRow(ctx, `INSERT INTO sets
		(set_num, name, year, theme, num_parts, img_url, location_id, condition, notes, added_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now()) RETURNING id`, v.SetNum, v.Name, v.Year, v.Theme, v.NumParts, v.ImgURL,
			nullID(v.LocationID), v.Condition, v.Notes).Scan(&id); err != nil {
			return err
		}
		return notify(ctx, tx)
	})
	return id, dbError(err)
}

// UpdateSet changes location, condition and notes.
func (s *Store) UpdateSet(ctx context.Context, v Set) error {
	return changed(s.exec(ctx, "UPDATE sets SET location_id = $1, condition = $2, notes = $3 WHERE id = $4",
		nullID(v.LocationID), v.Condition, v.Notes, v.ID))
}

// DeleteSet removes a set from the inventory.
func (s *Store) DeleteSet(ctx context.Context, id int64) error {
	return changed(s.exec(ctx, "DELETE FROM sets WHERE id = $1", id))
}
