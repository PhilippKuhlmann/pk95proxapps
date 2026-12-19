package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// HashCost is what a password hash costs, like Laravel. Only tests make it cheaper.
var HashCost = 12

type User struct {
	ID            int64
	Username      string
	PasswordHash  string
	RememberToken string
}

func scanUser(row *sql.Row) (*User, error) {
	var u User
	var token sql.NullString
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &token)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.RememberToken = token.String
	return &u, nil
}

const userColumns = `SELECT id, username, password, remember_token FROM users `

func (s *Store) User(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.DB.QueryRowContext(ctx, userColumns+`WHERE id = ?`, id))
}

func (s *Store) UserByName(ctx context.Context, name string) (*User, error) {
	return scanUser(s.DB.QueryRowContext(ctx, userColumns+`WHERE username = ?`, name))
}

type userKey struct{}

// WithUser tells everything that handles a request who is signed in.
func WithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, userKey{}, u)
}

// UserFrom is the user who is signed in, nil without one.
func UserFrom(ctx context.Context) *User {
	u, _ := ctx.Value(userKey{}).(*User)
	return u
}

// HasUsers says whether the first account exists.
func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var found bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&found)
	return found, err
}

// CheckPassword compares with the stored hash. PHP writes "$2y$", which is the same as "$2a$".
func (u *User) CheckPassword(password string) bool {
	return checkHash(u.PasswordHash, password)
}

func checkHash(hash, password string) bool {
	if rest, ok := strings.CutPrefix(hash, "$2y$"); ok {
		hash = "$2a$" + rest
	}
	pw := []byte(password)
	if len(pw) > 72 { // PHP cuts here, Go's bcrypt refuses
		pw = pw[:72]
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), pw) == nil
}

var unknownUserHash, _ = bcrypt.GenerateFromPassword([]byte("unbekannt"), 12)

// Authenticate returns the user, or ErrNotFound for a wrong name or password alike. An unknown name
// takes as long as a wrong password.
func (s *Store) Authenticate(ctx context.Context, name, password string) (*User, error) {
	u, err := s.UserByName(ctx, name)
	if errors.Is(err, ErrNotFound) {
		checkHash(string(unknownUserHash), password)
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !u.CheckPassword(password) {
		return nil, ErrNotFound
	}
	return u, nil
}

// HashPassword writes the hash the way PHP does, so that 1.x accepts it too.
func HashPassword(password string) (string, error) {
	pw := []byte(password)
	if len(pw) > 72 {
		pw = pw[:72]
	}
	hash, err := bcrypt.GenerateFromPassword(pw, HashCost)
	if err != nil {
		return "", err
	}
	return "$2y$" + strings.TrimPrefix(string(hash), "$2a$"), nil
}

// CreateFirstUser creates the first account; ErrNotFound when there is one already. Of two requests
// at the same time only one succeeds.
func (s *Store) CreateFirstUser(ctx context.Context, name, password string) (*User, error) {
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	now := DBTime(s.now())
	res, err := s.DB.ExecContext(ctx, `INSERT INTO users (username, password, created_at, updated_at)
		SELECT ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM users)`, name, hash, now, now)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, errors.Join(ErrNotFound, err)
	}
	return s.UserByName(ctx, name)
}

// RememberToken returns the user's token for "Angemeldet bleiben" and creates it when missing.
func (s *Store) RememberToken(ctx context.Context, u *User) (string, error) {
	if u.RememberToken != "" {
		return u.RememberToken, nil
	}
	token := randomHex(30) // 60 characters like Laravel's
	if _, err := s.DB.ExecContext(ctx, `UPDATE users SET remember_token = ?
		WHERE id = ? AND coalesce(remember_token, '') = ''`, token, u.ID); err != nil {
		return "", err
	}
	fresh, err := s.User(ctx, u.ID)
	if err != nil {
		return "", err
	}
	u.RememberToken = fresh.RememberToken
	return u.RememberToken, nil
}

// ForgetDevices replaces the remember token: "Angemeldet bleiben" ends on all of the user's devices.
func (s *Store) ForgetDevices(ctx context.Context, userID int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET remember_token = ? WHERE id = ?`, randomHex(30), userID)
	return err
}

// SetPassword also ends every sign-in of the user: the sessions, also those of 1.x in case of going back,
// and "Angemeldet bleiben".
func (s *Store) SetPassword(ctx context.Context, userID int64, password string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	return s.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE users SET password = ?, remember_token = ?, updated_at = ? WHERE id = ?`,
			hash, randomHex(30), DBTime(s.now()), userID)
		for _, table := range []string{"web_sessions", "sessions"} {
			if err == nil {
				_, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id = ?`, userID)
			}
		}
		return err
	})
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// ---- sessions ---------------------------------------------------------------------------------

// Session is a browser's session. Data holds short-lived values: messages for the next page, the
// address to return to after signing in, a passkey challenge.
type Session struct {
	ID      string // hash of the cookie
	UserID  int64  // 0 = not signed in
	CSRF    string
	Data    map[string]json.RawMessage
	LastUse time.Time
	Expires time.Time
}

func sessionID(cookie string) string {
	sum := sha256.Sum256([]byte(cookie))
	return hex.EncodeToString(sum[:])
}

// NewSession starts a session and returns the value of its cookie.
func (s *Store) NewSession(ctx context.Context, userID int64, lifetime time.Duration) (*Session, string, error) {
	cookie := randomHex(32)
	now := s.now()
	sess := &Session{
		ID: sessionID(cookie), UserID: userID, CSRF: randomHex(20), Data: map[string]json.RawMessage{},
		LastUse: now, Expires: now.Add(lifetime),
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO web_sessions (id, user_id, csrf, last_use, expires_at)
		VALUES (?, nullif(?, 0), ?, ?, ?)`, sess.ID, userID, sess.CSRF, now.Unix(), sess.Expires.Unix())
	return sess, cookie, err
}

// Session finds the session of a cookie; an expired one counts as not found.
func (s *Store) Session(ctx context.Context, cookie string) (*Session, error) {
	sess := &Session{ID: sessionID(cookie)}
	var data string
	var lastUse, expires int64
	err := s.DB.QueryRowContext(ctx, `SELECT coalesce(user_id, 0), csrf, data, last_use, expires_at
		FROM web_sessions WHERE id = ? AND expires_at > ?`, sess.ID, s.now().Unix()).
		Scan(&sess.UserID, &sess.CSRF, &data, &lastUse, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal([]byte(data), &sess.Data) != nil || sess.Data == nil {
		sess.Data = map[string]json.RawMessage{}
	}
	sess.LastUse, sess.Expires = time.Unix(lastUse, 0), time.Unix(expires, 0)
	return sess, nil
}

// Touch renews the session; used also moves the time of the last real use, which the polls of an
// open page must not do.
func (s *Store) Touch(ctx context.Context, sess *Session, used bool, lifetime time.Duration) error {
	now := s.now()
	sess.Expires = now.Add(lifetime)
	if used {
		sess.LastUse = now
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE web_sessions SET expires_at = ?,
		last_use = CASE WHEN ? THEN ? ELSE last_use END WHERE id = ?`, sess.Expires.Unix(), used, now.Unix(), sess.ID)
	return err
}

// PutSessionData saves Data.
func (s *Store) PutSessionData(ctx context.Context, sess *Session) error {
	data, err := json.Marshal(sess.Data)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE web_sessions SET data = ? WHERE id = ?`, string(data), sess.ID)
	return err
}

// EndSession deletes the session.
func (s *Store) EndSession(ctx context.Context, sess *Session) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM web_sessions WHERE id = ?`, sess.ID)
	return err
}

// PruneSessions deletes the expired ones.
func (s *Store) PruneSessions(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM web_sessions WHERE expires_at <= ?`, s.now().Unix())
	return err
}
