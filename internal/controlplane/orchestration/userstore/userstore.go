// Package userstore keeps the web's users and their sessions (issue #114), a
// domain store of the orchestration database reached through the root
// package's Users(), as Omnara's storage facade reaches its stores (issue
// #404). It imports the generated store and never the root package.
//
// Each rule names the reference it is learned from
// (docs/research/2026-11-10-web-login.md):
//
//   - no password is shipped; the owner makes a user on the server, with a
//     password of at least 8 characters: Coder and Omnigent;
//   - the password is kept as bcrypt at cost 10: 9router, 9router-go,
//     new-api and CLIProxyAPI;
//   - a session is a row holding the SHA-256 of the cookie's secret: Coder,
//     and how client tokens are kept here;
//   - it lasts 30 days (the owner, 2026-11-10, with new-api's number) and is
//     extended as it is used, written at most once an hour: Coder;
//   - a new password ends every session of the user: Coder, Omnigent, new-api;
//   - an unknown name costs the same work as a wrong password: Omnigent.
package userstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/storeutil"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const (
	// SessionLifetime is how long a web session lasts after its last use.
	SessionLifetime = 30 * 24 * time.Hour
	// sessionExtendEvery bounds how often a session in use is written, its end and its last use, as every
	// credential's last use is (issue #996).
	sessionExtendEvery = bearertoken.TouchEvery
	// MinPasswordLength is Omnigent's; bcrypt reads no more than 72 bytes.
	MinPasswordLength = 8
	maxPasswordBytes  = 72
	passwordCost      = 10
	sessionBytes      = 32
)

// ErrBadCredentials says a name and a password do not match a user. It does
// not say which of the two is wrong.
var ErrBadCredentials = errors.New("the name or the password is wrong")

// User is someone who signs in to the web. A user acts as the owner.
type User struct {
	ID        string
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Session is a signed-in browser.
type Session struct {
	ID string
	// Secret is what the cookie holds; set only by SignIn.
	Secret    string
	ExpiresAt time.Time
}

// Store keeps users and web sessions.
type Store struct {
	db     *sql.DB
	readDB *sql.DB
	clock  platform.Clock
	newID  func(prefix string) string
	// signal wakes the orchestration's event readers after each commit.
	signal func()
}

// New returns the Store over the orchestration database. signal is the
// root's, called after each commit as for every other write.
func New(db *sql.DB, clock platform.Clock, newID func(prefix string) string, signal func()) *Store {
	return &Store{db: db, readDB: db, clock: clock, newID: newID, signal: signal}
}

// WithReadDB routes read-only queries to db for WAL concurrency (issue #1895).
func (s *Store) WithReadDB(db *sql.DB) *Store {
	if db != nil {
		s.readDB = db
	}

	return s
}

func (s *Store) write(ctx context.Context, fn func(q *store.Queries, now int64) error) error {
	return storeutil.Write(ctx, s.db, s.clock, s.signal, fn)
}

func (s *Store) read() *store.Queries {
	return store.New(s.readDB)
}

// dummyHash is compared against when no user has the name, so that the
// answer takes as long as for a wrong password.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("no user has this password"), passwordCost)

func hashPassword(password string) (string, error) {
	switch {
	case len([]rune(password)) < MinPasswordLength:
		return "", fmt.Errorf("%w: a password has at least %d characters", storeerr.ErrInvalid, MinPasswordLength)
	case len(password) > maxPasswordBytes:
		return "", fmt.Errorf("%w: a password has at most %d bytes", storeerr.ErrInvalid, maxPasswordBytes)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), passwordCost)
	if err != nil {
		return "", fmt.Errorf("hashing the password: %w", err)
	}

	return string(hash), nil
}

// AddUser makes a user of the web. The password is hashed; it is kept nowhere.
func (s *Store) AddUser(ctx context.Context, name, password string) (User, error) {
	if !storeutil.NamePattern.MatchString(name) {
		return User{}, fmt.Errorf("%w: a user's name is lowercase letters, digits and dashes", storeerr.ErrInvalid)
	}

	hash, err := hashPassword(password)
	if err != nil {
		return User{}, err
	}

	id := s.newID("usr")

	var out User

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.InsertUser(ctx, store.InsertUserParams{ID: id, Name: name, PasswordHash: hash, Now: now}); err != nil {
			return fmt.Errorf("%w: inserting user %q: %w", storeerr.ErrConflict, name, err)
		}

		out = User{ID: id, Name: name, CreatedAt: storeutil.Millis(now), UpdatedAt: storeutil.Millis(now)}

		return nil
	})
	if err != nil {
		return User{}, fmt.Errorf("adding a user: %w", err)
	}

	return out, nil
}

// SetUserPassword gives a user a new password and ends every session of theirs.
func (s *Store) SetUserPassword(ctx context.Context, name, password string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		u, err := q.GetUserByName(ctx, name)
		if err != nil {
			return storeutil.NotFound(err, "user", name)
		}

		_, err = q.SetUserPassword(ctx, store.SetUserPasswordParams{PasswordHash: hash, Now: now, Name: name})
		if err != nil {
			return fmt.Errorf("storing the password of %s: %w", name, err)
		}

		if err := q.RevokeWebSessionsOfUser(ctx, store.RevokeWebSessionsOfUserParams{
			Now: validInt(now), Reason: reason(bearertoken.RevokedPasswordChanged), UserID: u.ID,
		}); err != nil {
			return fmt.Errorf("ending the sessions of %s: %w", name, err)
		}

		return nil
	})
}

// ListUsers returns the users by name.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.read().ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}

	out := make([]User, 0, len(rows))
	for _, r := range rows {
		out = append(out, User{
			ID: r.ID, Name: r.Name, CreatedAt: storeutil.Millis(r.CreatedAt), UpdatedAt: storeutil.Millis(r.UpdatedAt),
		})
	}

	return out, nil
}

// SignIn checks a name and a password and opens a session. A wrong name or
// password is ErrBadCredentials.
func (s *Store) SignIn(ctx context.Context, name, password string) (Session, error) {
	u, err := s.read().GetUserByName(ctx, name)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))

		return Session{}, ErrBadCredentials
	case err != nil:
		return Session{}, fmt.Errorf("reading user %s: %w", name, err)
	}

	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return Session{}, ErrBadCredentials
	}

	raw := make([]byte, sessionBytes)
	if _, err := rand.Read(raw); err != nil {
		return Session{}, fmt.Errorf("making a session's secret: %w", err)
	}

	out := Session{ID: s.newID("ses"), Secret: base64.RawURLEncoding.EncodeToString(raw)}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		// Sessions that ended are cleared when someone signs in.
		if err := q.DeleteExpiredWebSessions(ctx, now); err != nil {
			return fmt.Errorf("clearing ended sessions: %w", err)
		}

		expires := now + SessionLifetime.Milliseconds()
		out.ExpiresAt = storeutil.Millis(expires)

		return q.InsertWebSession(ctx, store.InsertWebSessionParams{
			ID: out.ID, UserID: u.ID, SecretHash: bearertoken.Hash(out.Secret), Now: now, ExpiresAt: expires,
		})
	})
	if err != nil {
		return Session{}, fmt.Errorf("opening a session: %w", err)
	}

	return out, nil
}

// AuthenticateSession returns the user a cookie's secret signs in, with its
// id and name only, and the session. An unknown or ended session is
// storeerr.ErrNotFound. A session in use is extended.
func (s *Store) AuthenticateSession(ctx context.Context, secret string) (User, Session, error) {
	if secret == "" {
		return User{}, Session{}, fmt.Errorf("%w: no session", storeerr.ErrNotFound)
	}

	row, err := s.read().GetWebSessionByHash(ctx, bearertoken.Hash(secret))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, Session{}, fmt.Errorf("%w: no session has this secret", storeerr.ErrNotFound)
	}

	if err != nil {
		return User{}, Session{}, fmt.Errorf("authenticating a session: %w", err)
	}

	now := s.clock.Now().UnixMilli()
	if row.ExpiresAt <= now {
		return User{}, Session{}, fmt.Errorf("%w: session %s has ended", storeerr.ErrNotFound, row.ID)
	}

	expires := row.ExpiresAt

	if fresh := now + SessionLifetime.Milliseconds(); fresh-expires >= sessionExtendEvery.Milliseconds() {
		extended, err := s.extendSession(ctx, row.ID, now)
		if err != nil {
			return User{}, Session{}, fmt.Errorf("extending session %s: %w", row.ID, err)
		}

		if extended {
			expires = fresh
		}
	}

	return User{ID: row.UserID, Name: row.UserName}, Session{ID: row.ID, ExpiresAt: storeutil.Millis(expires)}, nil
}

// extendSession moves a session's end to a lifetime from now and writes its last use, and reports whether it did:
// not for a session revoked since it was read, nor one another request moved within the hour (issue #996), as the
// other credentials' touches are bounded in their query.
func (s *Store) extendSession(ctx context.Context, id string, now int64) (bool, error) {
	fresh := now + SessionLifetime.Milliseconds()

	var n int64

	err := s.write(ctx, func(q *store.Queries, _ int64) error {
		var err error
		n, err = q.ExtendWebSession(ctx, store.ExtendWebSessionParams{
			ExpiresAt: fresh, Now: validInt(now), ID: id, Before: fresh - sessionExtendEvery.Milliseconds(),
		})

		return err
	})

	return n == 1, err
}

// SignOut ends a session: it is kept, revoked, until its end passes (issue #996). One that is gone or ended already
// is no error.
func (s *Store) SignOut(ctx context.Context, sessionID string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.RevokeWebSession(ctx, store.RevokeWebSessionParams{
			Now: validInt(now), Reason: reason(bearertoken.RevokedSignedOut), ID: sessionID,
		}); err != nil {
			return fmt.Errorf("ending session %s: %w", sessionID, err)
		}

		return nil
	})
}

func validInt(v int64) sql.NullInt64 { return sql.NullInt64{Int64: v, Valid: true} }

func reason(r bearertoken.RevokeReason) sql.NullString {
	return sql.NullString{String: string(r), Valid: true}
}
