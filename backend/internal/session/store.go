package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"sync"
	"time"

	"webfile/internal/identity"
	"webfile/internal/persistence"
)

const CookieName = "webfile_session"
const SecureCookieName = "__Host-webfile_session"

type Store struct {
	state    *persistence.Store
	ttl      time.Duration
	secure   bool
	mu       sync.Mutex
	watchers map[string]map[context.Context]context.CancelFunc
}

func New(ttl time.Duration, secure bool, state *persistence.Store) *Store {
	return &Store{state: state, ttl: ttl, secure: secure, watchers: make(map[string]map[context.Context]context.CancelFunc)}
}

// Watch ties a long-lived request to the browser session that authorized it.
func (s *Store) Watch(r *http.Request) (context.Context, func(), bool) {
	key, ok := s.Key(r)
	if !ok {
		return nil, nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.state.GetSession(key)
	if !ok || !time.Now().Before(rec.ExpiresAt) {
		return nil, nil, false
	}
	ctx, cancel := context.WithDeadline(r.Context(), rec.ExpiresAt)
	if s.watchers[key] == nil {
		s.watchers[key] = make(map[context.Context]context.CancelFunc)
	}
	s.watchers[key][ctx] = cancel
	return ctx, func() {
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.watchers[key], ctx)
		if len(s.watchers[key]) == 0 {
			delete(s.watchers, key)
		}
	}, true
}

func (s *Store) Create(w http.ResponseWriter, id identity.Identity) (string, error) {
	tokenValue, err := randomToken(32)
	if err != nil {
		return "", err
	}
	csrf, err := randomToken(24)
	if err != nil {
		return "", err
	}
	expires := time.Now().Add(s.ttl)
	if err := s.state.PutSession(tokenHash(tokenValue), persistence.SessionRecord{
		Username:  id.Username,
		ExpiresAt: expires,
		CSRFToken: csrf,
	}); err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(),
		Value:    tokenValue,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
		Expires:  expires,
		MaxAge:   int(s.ttl.Seconds()),
	})
	return csrf, nil
}

func (s *Store) Get(r *http.Request) (identity.Identity, string, bool) {
	cookie, err := r.Cookie(s.cookieName())
	if err != nil || cookie.Value == "" {
		return identity.Identity{}, "", false
	}
	rec, ok := s.state.GetSession(tokenHash(cookie.Value))
	if !ok || !time.Now().Before(rec.ExpiresAt) {
		if ok {
			_ = s.state.DeleteSession(tokenHash(cookie.Value))
		}
		return identity.Identity{}, "", false
	}
	id, err := identity.Lookup(rec.Username)
	if err != nil {
		return identity.Identity{}, "", false
	}
	return id, rec.CSRFToken, true
}

// Key returns a non-secret, stable key for the current browser session.
func (s *Store) Key(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(s.cookieName())
	if err != nil || cookie.Value == "" {
		return "", false
	}
	return tokenHash(cookie.Value), true
}

func (s *Store) VerifyCSRF(r *http.Request) bool {
	_, expected, ok := s.Get(r)
	if !ok || expected == "" {
		return false
	}
	provided := r.Header.Get("X-WebFile-CSRF")
	if len(provided) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func (s *Store) Delete(w http.ResponseWriter, r *http.Request) error {
	if key, ok := s.Key(r); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.state.DeleteSession(key); err != nil {
			return err
		}
		for _, cancel := range s.watchers[key] {
			cancel()
		}
		delete(s.watchers, key)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
		Expires:  time.Unix(1, 0),
		MaxAge:   -1,
	})
	return nil
}

func (s *Store) cookieName() string {
	if s.secure {
		return SecureCookieName
	}
	return CookieName
}

func (s *Store) Sweep() int {
	removed, _ := s.state.SweepSessions(time.Now())
	return removed
}

func randomToken(bytes int) (string, error) {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	value := base64.RawURLEncoding.EncodeToString(b)
	if value == "" {
		return "", errors.New("could not generate token")
	}
	return value, nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
