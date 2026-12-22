package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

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
	ID   int64
	Name string
	Role string
	hash string // set by Authenticate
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
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	key, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	return subtle.ConstantTimeCompare(key, derive(password, salt, time, memory)) == 1
}

// dummyHash makes a login with an unknown name as slow as with a known one.
var dummyHash = sync.OnceValue(func() string { return hashPassword(rand.Text()) })

// throttle locks a name for a while after too many wrong passwords.
type throttle struct {
	mu    sync.Mutex
	names map[[sha256.Size]byte]failures
}

type failures struct {
	count int
	last  time.Time
}

// throttleKey has a fixed size: the name itself would keep the whole form of
// the request in memory.
func throttleKey(name string) [sha256.Size]byte { return sha256.Sum256([]byte(nameKey(name))) }

// attempt reports whether a login may be tried. It counts as a failure until
// success is called, so parallel attempts cannot get around the limit.
func (t *throttle) attempt(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for n, f := range t.names {
		if time.Since(f.last) >= lockTime {
			delete(t.names, n)
		}
	}
	f := t.names[throttleKey(name)]
	if f.count >= maxFailures {
		return false
	}
	if t.names == nil {
		t.names = map[[sha256.Size]byte]failures{}
	}
	t.names[throttleKey(name)] = failures{f.count + 1, time.Now()}
	return true
}

func (t *throttle) success(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.names, throttleKey(name))
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CountUsers returns the number of accounts.
func (s *Store) CountUsers(ctx context.Context) (n int, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n)
	return n, err
}

// Users lists all accounts.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, role FROM users ORDER BY name_key")
	return collect(rows, err, func(r *sql.Rows, u *User) error { return r.Scan(&u.ID, &u.Name, &u.Role) })
}

// CreateFirstAdmin creates the first account and fails if there is one.
func (s *Store) CreateFirstAdmin(ctx context.Context, name, password string) error {
	hash := hashPassword(password)
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return errSetupDone
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO users (name, name_key, role, password_hash) VALUES (?, ?, ?, ?)",
			name, nameKey(name), roleAdmin, hash)
		return err
	})
}

// AddUser creates an account.
func (s *Store) AddUser(ctx context.Context, name, role, password string) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO users (name, name_key, role, password_hash) VALUES (?, ?, ?, ?)",
		name, nameKey(name), role, hashPassword(password))
	return dbError(err)
}

// keepAdmin fails if a change left the app without an admin.
func keepAdmin(ctx context.Context, tx *sql.Tx) error {
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE role = ?", roleAdmin).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return errLastAdmin
	}
	return nil
}

// SetRole changes the role of an account.
func (s *Store) SetRole(ctx context.Context, id int64, role string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := changed(tx.ExecContext(ctx, "UPDATE users SET role = ? WHERE id = ?", role, id)); err != nil {
			return err
		}
		return keepAdmin(ctx, tx)
	})
}

// DeleteUser deletes an account and its sessions.
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := changed(tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)); err != nil {
			return err
		}
		return keepAdmin(ctx, tx)
	})
}

// SetPassword changes a password and ends all sessions of the account. With
// oldHash it fails if the password was changed in the meantime.
func (s *Store) SetPassword(ctx context.Context, id int64, oldHash, password string) error {
	hash := hashPassword(password)
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := changed(tx.ExecContext(ctx, `UPDATE users SET password_hash = ?1
			WHERE id = ?2 AND (?3 = '' OR password_hash = ?3)`, hash, id, oldHash)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", id)
		return err
	})
}

// Authenticate returns the account for a name and password, or errNotFound.
func (s *Store) Authenticate(ctx context.Context, name, password string) (*User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, "SELECT id, name, role, password_hash FROM users WHERE name_key = ?", nameKey(name)).
		Scan(&u.ID, &u.Name, &u.Role, &u.hash)
	if errors.Is(err, sql.ErrNoRows) {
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
	now := time.Now()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at < ?", now.Unix()); err != nil {
		return "", err
	}
	err := changed(s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, expires_at)
		SELECT ?, id, ? FROM users WHERE id = ? AND password_hash = ?`,
		tokenHash(token), now.Add(sessionLifetime).Unix(), u.ID, u.hash))
	return token, err
}

// SessionUser returns the account of a session, or errNotFound.
func (s *Store) SessionUser(ctx context.Context, token string) (*User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `SELECT u.id, u.name, u.role FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`, tokenHash(token), time.Now().Unix()).Scan(&u.ID, &u.Name, &u.Role)
	if err != nil {
		return nil, dbError(err)
	}
	return &u, nil
}

// EndSession deletes a session.
func (s *Store) EndSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash(token))
	return err
}
