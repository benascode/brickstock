package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"
)

// Roles, from most to least rights.
const (
	roleAdmin  = "admin"  // everything, including accounts
	roleEditor = "editor" // sets and locations
	roleViewer = "viewer" // look and count parts
)

const (
	sessionLifetime = 30 * 24 * time.Hour
	maxFailures     = 5
	lockTime        = time.Minute
	minPassword     = 10
)

// User is an account.
type User struct {
	ID       int64
	Name     string
	Role     string
	Language string // see languages
	hash     string // set by Authenticate
}

// CanEdit reports whether the user may change sets and locations.
func (u *User) CanEdit() bool { return u != nil && (u.Role == roleAdmin || u.Role == roleEditor) }

// IsAdmin reports whether the user may manage accounts.
func (u *User) IsAdmin() bool { return u != nil && u.Role == roleAdmin }

// Argon2id parameters as recommended by OWASP. Every hash stores its own.
const (
	argonTime   = 2
	argonMemory = 19 * 1024
	argonKey    = 32
)

// hashing limits the memory that parallel logins can use.
var hashing = make(chan struct{}, 4)

func derive(password string, salt []byte, time, memory uint32) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return argon2.IDKey([]byte(password), salt, time, memory, 1, argonKey)
}

func hashPassword(password string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // never fails
	key := derive(password, salt, argonTime, argonMemory)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=1$%s$%s", argonMemory, argonTime,
		enc.EncodeToString(salt), enc.EncodeToString(key))
}

func checkPassword(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 {
		return false
	}
	var memory, time uint32
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=1", &memory, &time); err != nil {
		return false
	}
	if memory > 1<<17 || time < 1 || time > 10 { // from a damaged backup
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	key, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	return subtle.ConstantTimeCompare(key, derive(password, salt, time, memory)) == 1
}

// dummyHash makes a login with an unknown name as slow as with a known one.
var dummyHash = sync.OnceValue(func() string { return hashPassword(rand.Text()) })

// attemptLogin reports whether a login may be tried: too many wrong passwords
// lock a name for a while. It counts as a failure until loginSucceeded is
// called, so parallel attempts cannot get around the limit.
func (s *Store) attemptLogin(ctx context.Context, name string) (ok bool, err error) {
	key := sha256.Sum256([]byte(nameKey(name)))
	err = s.db.QueryRow(ctx, `INSERT INTO login_failures AS f (name_hash, failures, last_at) VALUES ($1, 1, now())
		ON CONFLICT (name_hash) DO UPDATE SET
			failures = CASE WHEN f.last_at > now() - $2::interval THEN f.failures + 1 ELSE 1 END,
			last_at = CASE WHEN f.last_at > now() - $2::interval AND f.failures >= $3 THEN f.last_at ELSE now() END
		RETURNING failures <= $3`, key[:], lockTime, maxFailures).Scan(&ok)
	return ok, err
}

func (s *Store) loginSucceeded(ctx context.Context, name string) error {
	key := sha256.Sum256([]byte(nameKey(name)))
	_, err := s.db.Exec(ctx, "DELETE FROM login_failures WHERE name_hash = $1", key[:])
	return err
}

// SetupCode returns the code that is needed to create the first account, or
// "" if there is one already. All instances of the app share it.
func (s *Store) SetupCode(ctx context.Context) (string, error) {
	n, err := s.CountUsers(ctx)
	if err != nil || n > 0 {
		return "", err
	}
	if _, err := s.exec(ctx, `INSERT INTO meta (key, value) SELECT 'setup_code', $1
		WHERE NOT EXISTS (SELECT 1 FROM users) ON CONFLICT DO NOTHING`, rand.Text()[:12]); err != nil {
		return "", err
	}
	return s.meta(ctx, "setup_code")
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CountUsers returns the number of accounts.
func (s *Store) CountUsers(ctx context.Context) (n int, err error) {
	err = s.db.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&n)
	return n, err
}

// Users lists all accounts.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.Query(ctx, "SELECT id, name, role FROM users ORDER BY name_key")
	return collect(rows, err, func(r pgx.Rows, u *User) error { return r.Scan(&u.ID, &u.Name, &u.Role) })
}

// CreateFirstAdmin creates the first account and fails if there is one.
func (s *Store) CreateFirstAdmin(ctx context.Context, name, password string) error {
	hash := hashPassword(password)
	return s.tx(ctx, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return errSetupDone
		}
		_, err := tx.Exec(ctx, "INSERT INTO users (name, name_key, role, password_hash) VALUES ($1, $2, $3, $4)",
			name, nameKey(name), roleAdmin, hash)
		if err == nil {
			_, err = tx.Exec(ctx, "DELETE FROM meta WHERE key = 'setup_code'")
		}
		return err
	})
}

// AddUser creates an account.
func (s *Store) AddUser(ctx context.Context, name, role, password string) error {
	_, err := s.db.Exec(ctx, "INSERT INTO users (name, name_key, role, password_hash) VALUES ($1, $2, $3, $4)",
		name, nameKey(name), role, hashPassword(password))
	return dbError(err)
}

// keepAdmin fails if a change left the app without an admin.
func keepAdmin(ctx context.Context, tx pgx.Tx) error {
	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM users WHERE role = $1", roleAdmin).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return errLastAdmin
	}
	return nil
}

// SetRole changes the role of an account.
func (s *Store) SetRole(ctx context.Context, id int64, role string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := changed(tx.Exec(ctx, "UPDATE users SET role = $1 WHERE id = $2", role, id)); err != nil {
			return err
		}
		return keepAdmin(ctx, tx)
	})
}

// DeleteUser deletes an account and its sessions.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := changed(tx.Exec(ctx, "DELETE FROM users WHERE id = $1", id)); err != nil {
			return err
		}
		return keepAdmin(ctx, tx)
	})
}

// SetPassword changes a password and ends all sessions of the account. With
// oldHash it fails if the password was changed in the meantime.
func (s *Store) SetPassword(ctx context.Context, id int64, oldHash, password string) error {
	hash := hashPassword(password)
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := changed(tx.Exec(ctx, `UPDATE users SET password_hash = $1
			WHERE id = $2 AND ($3 = '' OR password_hash = $3)`, hash, id, oldHash)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM sessions WHERE user_id = $1", id)
		return err
	})
}

// Authenticate returns the account for a name and password, or errNotFound.
func (s *Store) Authenticate(ctx context.Context, name, password string) (*User, error) {
	var u User
	err := s.db.QueryRow(ctx, "SELECT id, name, role, language, password_hash FROM users WHERE name_key = $1", nameKey(name)).
		Scan(&u.ID, &u.Name, &u.Role, &u.Language, &u.hash)
	if errors.Is(err, pgx.ErrNoRows) {
		checkPassword(dummyHash(), password)
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if !checkPassword(u.hash, password) {
		return nil, errNotFound
	}
	return &u, nil
}

// NewSession starts a session for an authenticated user and returns its token.
// Only a hash is stored. It fails with errNotFound if the password was changed
// after the login began: such a change must end all old logins.
func (s *Store) NewSession(ctx context.Context, u *User) (string, error) {
	token := rand.Text()
	// The lock waits for a change that is under way and then sees its result.
	err := changed(s.db.Exec(ctx, `INSERT INTO sessions (token_hash, user_id, expires_at)
		SELECT $1, id, $2::timestamptz FROM users WHERE id = $3 AND password_hash = $4 FOR SHARE`,
		tokenHash(token), time.Now().Add(sessionLifetime), u.ID, u.hash))
	return token, err
}

// SessionUser returns the account of a session, or errNotFound.
func (s *Store) SessionUser(ctx context.Context, token string) (*User, error) {
	var u User
	err := s.db.QueryRow(ctx, `SELECT u.id, u.name, u.role, u.language FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > now()`, tokenHash(token)).Scan(&u.ID, &u.Name, &u.Role, &u.Language)
	if err != nil {
		return nil, dbError(err)
	}
	return &u, nil
}

// SetLanguage stores the language of the pages for a user.
func (s *Store) SetLanguage(ctx context.Context, id int64, language string) error {
	return changed(s.exec(ctx, "UPDATE users SET language = $1 WHERE id = $2", language, id))
}

// EndSession deletes a session.
func (s *Store) EndSession(ctx context.Context, token string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM sessions WHERE token_hash = $1", tokenHash(token))
	return err
}
