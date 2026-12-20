package session

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"webfile/internal/identity"
	"webfile/internal/persistence"
)

func TestSessionWatchEndsOnLogoutOrExpiry(t *testing.T) {
	for _, name := range []string{"logout", "expiry"} {
		t.Run(name, func(t *testing.T) {
			state, err := persistence.Open(filepath.Join(t.TempDir(), "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			store := New(time.Hour, false, state)
			response := httptest.NewRecorder()
			if _, err := store.Create(response, identity.Identity{Username: "user"}); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest("GET", "/api/fs/ws", nil)
			request.AddCookie(response.Result().Cookies()[0])
			if name == "expiry" {
				key, _ := store.Key(request)
				if err := state.PutSession(key, persistence.SessionRecord{Username: "user", ExpiresAt: time.Now().Add(100 * time.Millisecond)}); err != nil {
					t.Fatal(err)
				}
			}
			ctx, release, ok := store.Watch(request)
			if !ok {
				t.Fatal("valid session could not be watched")
			}
			defer release()
			want := context.DeadlineExceeded
			if name == "logout" {
				want = context.Canceled
				if err := store.Delete(httptest.NewRecorder(), request); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-ctx.Done():
				if ctx.Err() != want {
					t.Fatalf("got %v, want %v", ctx.Err(), want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("session watch remained active")
			}
			if _, release, ok := store.Watch(request); ok {
				release()
				t.Fatal("ended session could still be watched")
			}
		})
	}
}

func TestSessionSurvivesStateReopen(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	state, err := persistence.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.Current()
	if err != nil {
		t.Skipf("current identity unavailable: %v", err)
	}
	store := New(time.Hour, false, state)
	recorder := httptest.NewRecorder()
	csrf, err := store.Create(recorder, id)
	if err != nil {
		t.Fatal(err)
	}
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies=%d", len(cookies))
	}

	reopened, err := persistence.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	store2 := New(time.Hour, false, reopened)
	req := httptest.NewRequest("GET", "http://example/api/session", nil)
	req.AddCookie(cookies[0])
	got, gotCSRF, ok := store2.Get(req)
	if !ok || got.Username != id.Username || gotCSRF != csrf {
		t.Fatalf("got=%+v csrf=%q ok=%v", got, gotCSRF, ok)
	}
	key, ok := store2.Key(req)
	if !ok || key == "" || key == cookies[0].Value {
		t.Fatalf("key=%q ok=%v", key, ok)
	}
}
