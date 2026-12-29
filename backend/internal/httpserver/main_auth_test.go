package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webfile/internal/identity"
	"webfile/internal/launcher"
	"webfile/internal/persistence"
	"webfile/internal/session"
	"webfile/internal/thumbnailcache"
	"webfile/internal/worker"
)

func TestElevationDropFailureCanBeRetried(t *testing.T) {
	state, err := persistence.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.Current()
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(time.Hour, false, state)
	issued := httptest.NewRecorder()
	csrf, err := sessions.Create(issued, id)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "launcher.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan launcher.Request, 2)
	go func() {
		for _, response := range []launcher.Response{{Error: "temporary error"}, {OK: true}} {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			var command launcher.Request
			_ = json.NewDecoder(conn).Decode(&command)
			received <- command
			_ = json.NewEncoder(conn).Encode(response)
			_ = conn.Close()
		}
	}()
	workers := worker.NewManager("", "", "", listener.Addr().String(), "", thumbnailcache.NewAuthorizer())
	server := NewMain(MainOptions{AuthMode: "pam", Sessions: sessions, State: state, Workers: workers})
	request := httptest.NewRequest(http.MethodDelete, "http://localhost/api/elevation", nil)
	request.AddCookie(issued.Result().Cookies()[0])
	request.Header.Set("X-WebFile-CSRF", csrf)
	key, _ := sessions.Key(request)
	released := false
	grant := elevationState{token: "grant", process: &worker.Process{ElevationExpiresAt: time.Now().Add(time.Minute)}, release: func() { released = true }}
	server.elevations[key] = []elevationState{grant}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway || released {
		t.Fatalf("failed revocation was acknowledged: status=%d, released=%v", response.Code, released)
	}
	if _, ok := server.elevationForRequest(request); ok {
		t.Fatal("requests still route to a worker pending revocation")
	}
	response = httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !released || len(server.elevations[key]) != 0 {
		t.Fatalf("retry did not clear the grant: status=%d, released=%v", response.Code, released)
	}
	for range 2 {
		command := <-received
		if command.Action != "drop-elevation" || command.ElevationToken != grant.token {
			t.Fatalf("unexpected revocation request: %+v", command)
		}
	}
}

func TestIdleElevationDropRefusesWorkStillFinishingAfterExpiry(t *testing.T) {
	state, err := persistence.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.Current()
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(time.Hour, false, state)
	issued := httptest.NewRecorder()
	csrf, err := sessions.Create(issued, id)
	if err != nil {
		t.Fatal(err)
	}
	workerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/tasks/seal-if-idle" {
			t.Errorf("Unexpected worker request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusConflict)
	}))
	defer workerAPI.Close()
	workerURL, err := url.Parse(workerAPI.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(workerURL)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", workerURL.Host)
	}}
	defer transport.CloseIdleConnections()
	proxy.Transport = transport
	s := NewMain(MainOptions{AuthMode: "pam", Sessions: sessions, State: state})
	request := httptest.NewRequest(http.MethodDelete, "/api/elevation", nil)
	request.AddCookie(issued.Result().Cookies()[0])
	request.Header.Set("X-WebFile-CSRF", csrf)
	request.Header.Set("X-WebFile-Elevation-Idle-Only", "1")
	key, _ := sessions.Key(request)
	s.elevations[key] = []elevationState{{token: "draining", process: &worker.Process{TaskProxy: proxy, ElevationExpiresAt: time.Now().Add(-time.Minute)}}}
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "elevated_work_running") || s.elevations[key][0].revoking {
		t.Fatalf("idle drop cleared or revoked a draining grant: %d %s", response.Code, response.Body)
	}
	oldScope := elevationScope(s.elevations[key][0])
	s.elevations[key] = append(s.elevations[key], elevationState{token: "new", process: &worker.Process{ElevationExpiresAt: time.Now().Add(time.Minute)}})
	request.Header.Del("X-WebFile-Elevation-Idle-Only")
	request.Header.Set("X-WebFile-Elevation-Scope", oldScope)
	response = httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "elevation_changed") || s.elevations[key][1].revoking {
		t.Fatalf("old confirmation cleared a new grant: %d %s", response.Code, response.Body)
	}
}

func TestElevationExpiryDisablesBrokerRoutingAndKeepsGrantRevocable(t *testing.T) {
	state, err := persistence.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.Current()
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(time.Hour, false, state)
	issued := httptest.NewRecorder()
	if _, err := sessions.Create(issued, id); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	request.AddCookie(issued.Result().Cookies()[0])
	key, ok := sessions.Key(request)
	if !ok {
		t.Fatal("missing session key")
	}
	server := NewMain(MainOptions{AuthMode: "pam", Sessions: sessions, State: state})
	process := &worker.Process{ElevationExpiresAt: time.Now().Add(time.Minute)}
	server.elevations[key] = []elevationState{{token: "grant", process: process}}
	if _, ok := server.elevationForRequest(request); !ok {
		t.Fatal("valid grant did not authorize the elevated worker")
	}

	process.ElevationExpiresAt = time.Now().Add(-time.Second)
	if state, ok := server.elevationForRequest(request); ok || state.process != nil {
		t.Fatal("an expired grant still routed elevated requests")
	}
	if grants := server.elevations[key]; len(grants) != 1 || grants[0].token != "grant" {
		t.Fatal("expiry discarded the grant needed to revoke the draining worker")
	}
	next := elevationState{token: "next", process: &worker.Process{ElevationExpiresAt: time.Now().Add(time.Minute)}}
	if replaced := server.registerElevationLocked(key, next); replaced.token != "" {
		t.Fatal("renewing elevation revoked the worker that was finishing its transfers")
	}
	if active, ok := server.elevationForRequest(request); !ok || active.token != next.token {
		t.Fatal("requests did not use the newly authorized worker")
	}
}

func TestJobActionsUseTheWorkerScopeOfTheDisplayedJobs(t *testing.T) {
	state, err := persistence.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.Current()
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(time.Hour, false, state)
	issued := httptest.NewRecorder()
	csrf, err := sessions.Create(issued, id)
	if err != nil {
		t.Fatal(err)
	}
	workerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-WebFile-Worker-Scope") != "" {
			t.Error("broker forwarded its worker-scope header")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer workerAPI.Close()
	target, err := url.Parse(workerAPI.URL)
	if err != nil {
		t.Fatal(err)
	}
	broker := NewMain(MainOptions{AuthMode: "pam", Sessions: sessions, State: state})
	request := func(method, path, scope string, grant elevationState, want int) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(issued.Result().Cookies()[0])
		r.Header.Set("X-WebFile-CSRF", csrf)
		r.Header.Set("X-WebFile-Worker-Scope", scope)
		key, _ := sessions.Key(r)
		broker.elevations[key] = []elevationState{grant}
		w := httptest.NewRecorder()
		broker.Handler().ServeHTTP(w, r)
		if w.Code != want || want == http.StatusConflict && !strings.Contains(w.Body.String(), "worker_scope_changed") {
			t.Fatalf("%s %s with scope %s returned %d: %s", method, path, scope, w.Code, w.Body)
		}
	}
	old := elevationState{token: "old", process: &worker.Process{ElevationExpiresAt: time.Now().Add(-time.Second)}}
	active := elevationState{token: "active", process: &worker.Process{ElevationExpiresAt: time.Now().Add(time.Minute), Proxy: httputil.NewSingleHostReverseProxy(target)}}
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodGet, "/api/fs/jobs/suspension"},
		{http.MethodPut, "/api/fs/jobs/suspension"},
		{http.MethodGet, "/api/fs/jobs/managed-sizes"},
		{http.MethodGet, "/api/fs/jobs/managed-sizes/schedule"},
		{http.MethodPut, "/api/fs/jobs/managed-sizes"},
		{http.MethodDelete, "/api/fs/jobs/managed-sizes?path=/Files/media"},
		{http.MethodPost, "/api/fs/jobs/thumbnail-scan"},
		{http.MethodPost, "/api/fs/jobs/retry-thumbnail"},
		{http.MethodPost, "/api/fs/jobs/remove-history"},
		{http.MethodGet, "/api/fs/thumbnails/failures"},
		{http.MethodDelete, "/api/fs/thumbnails/failures/failure"},
		{http.MethodGet, "/api/fs/thumbnails/jobs"},
		{http.MethodDelete, "/api/fs/thumbnails/jobs/same-id"},
		{http.MethodPost, "/api/fs/operations"},
	} {
		request(endpoint.method, endpoint.path, elevationScope(old), old, http.StatusConflict)
		request(endpoint.method, endpoint.path, "normal", active, http.StatusConflict)
		request(endpoint.method, endpoint.path, elevationScope(old), active, http.StatusConflict)
		request(endpoint.method, endpoint.path, elevationScope(active), active, http.StatusNoContent)
	}
}

func TestLogoutPersistenceFailureIsReportedAndCanBeRetried(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	state, err := persistence.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.Current()
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.New(time.Hour, false, state)
	created := httptest.NewRecorder()
	csrf, err := sessions.Create(created, id)
	if err != nil {
		t.Fatal(err)
	}
	cookie := created.Result().Cookies()[0]
	target := NewMain(MainOptions{AuthMode: "pam", Sessions: sessions, State: state})
	backup := filepath.Join(filepath.Dir(path), "backup.json")
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "http://localhost/api/logout", nil)
	request.AddCookie(cookie)
	request.Header.Set("X-WebFile-CSRF", csrf)
	response := httptest.NewRecorder()
	target.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("logout acknowledged failed persistence: %d %s", response.Code, response.Body.String())
	}
	if len(response.Result().Cookies()) != 0 {
		t.Fatal("failed logout discarded the cookie needed to retry")
	}
	if _, _, ok := sessions.Get(request); !ok {
		t.Fatal("failed mutation left memory inconsistent with persistent state")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, path); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	target.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("retry failed: %d %s", response.Code, response.Body.String())
	}
	if cookies := response.Result().Cookies(); len(cookies) != 1 || cookies[0].MaxAge != -1 {
		t.Fatalf("successful logout cookie: %v", cookies)
	}
	reopened, err := persistence.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := session.New(time.Hour, false, reopened).Get(request); ok {
		t.Fatal("successful logout was lost after reopening state")
	}
}

func proxyAuthTestServer(t *testing.T) (*MainServer, identity.Identity) {
	t.Helper()
	current, err := identity.Current()
	if err != nil {
		t.Fatal(err)
	}
	state, err := persistence.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	return NewMain(MainOptions{
		AuthMode:        "proxy",
		Sessions:        session.New(time.Hour, false, state),
		ProxyUserHeader: "X-Authenticated-User",
		ProxySecret:     strings.Repeat("a", 64),
		TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		LogoutURL:       "/_auth/logout",
		State:           state,
		CurrentUser:     current,
	}), current
}

func TestFolderSizeDiagnosticsRequiresAuthentication(t *testing.T) {
	target := NewMain(MainOptions{AuthMode: "pam", Sessions: session.New(time.Hour, false, nil)})
	request := httptest.NewRequest(http.MethodGet, "/api/fs/diagnostics/folder-sizes", nil)
	response := httptest.NewRecorder()
	target.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unexpected unauthenticated diagnostics response: %d %s", response.Code, response.Body.String())
	}
}

func TestHealthReportsBuildInformation(t *testing.T) {
	target := NewMain(MainOptions{Version: "1.0.0", Commit: "abc123", BuildDate: "2026-10-12T10:00:00Z"})
	request := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	response := httptest.NewRecorder()

	target.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		OK        bool   `json:"ok"`
		Version   string `json:"version"`
		Commit    string `json:"commit"`
		BuildDate string `json:"build_date"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if !payload.OK || payload.Version != "1.0.0" || payload.Commit != "abc123" || payload.BuildDate != "2026-10-12T10:00:00Z" {
		t.Fatalf("unexpected health payload: %#v", payload)
	}
}

func TestBasePathMountsUIAndAPI(t *testing.T) {
	target := NewMain(MainOptions{BasePath: "/tools/webfile", Version: "test"})

	rootRequest := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rootResponse := httptest.NewRecorder()
	target.Handler().ServeHTTP(rootResponse, rootRequest)
	if rootResponse.Code != http.StatusNotFound {
		t.Fatalf("unprefixed status = %d", rootResponse.Code)
	}

	redirectRequest := httptest.NewRequest(http.MethodGet, "/tools/webfile", nil)
	redirectResponse := httptest.NewRecorder()
	target.Handler().ServeHTTP(redirectResponse, redirectRequest)
	if redirectResponse.Code != http.StatusPermanentRedirect || redirectResponse.Header().Get("Location") != "/tools/webfile/" {
		t.Fatalf("redirect = %d %q", redirectResponse.Code, redirectResponse.Header().Get("Location"))
	}

	healthRequest := httptest.NewRequest(http.MethodGet, "/tools/webfile/api/health", nil)
	healthResponse := httptest.NewRecorder()
	target.Handler().ServeHTTP(healthResponse, healthRequest)
	if healthResponse.Code != http.StatusOK {
		t.Fatalf("prefixed health status = %d: %s", healthResponse.Code, healthResponse.Body.String())
	}

	uiRequest := httptest.NewRequest(http.MethodGet, "/tools/webfile/", nil)
	uiResponse := httptest.NewRecorder()
	target.Handler().ServeHTTP(uiResponse, uiRequest)
	if uiResponse.Code != http.StatusOK || !bytes.Contains(uiResponse.Body.Bytes(), []byte(`content="/tools/webfile/"`)) {
		t.Fatalf("prefixed UI response = %d: %s", uiResponse.Code, uiResponse.Body.String())
	}
}

func TestSameOriginUsesConfiguredOrigins(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/logout", nil)
	request.Header.Set("Origin", "https://files.example.test")
	if !sameOriginRequest(request, []string{"https://files.example.test"}) {
		t.Fatal("configured public origin was rejected")
	}
	if sameOriginRequest(request, []string{"https://other.example.test"}) {
		t.Fatal("unexpected public origin was accepted")
	}
}

func TestProxyAuthenticationCreatesLocalSessionForTrustedIdentity(t *testing.T) {
	target, current := proxyAuthTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("X-Authenticated-User", current.Username)
	request.Header.Set("X-WebFile-Proxy-Token", strings.Repeat("a", 64))
	response := httptest.NewRecorder()

	target.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Authenticated bool              `json:"authenticated"`
		Mode          string            `json:"mode"`
		User          identity.Identity `json:"user"`
		CSRFToken     string            `json:"csrf_token"`
		LogoutURL     string            `json:"logout_url"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Authenticated || payload.Mode != "proxy" || payload.User.Username != current.Username || payload.CSRFToken == "" {
		t.Fatalf("unexpected session payload: %#v", payload)
	}
	if payload.LogoutURL != "/_auth/logout" {
		t.Fatalf("logout URL = %q", payload.LogoutURL)
	}
	if len(response.Result().Cookies()) != 1 {
		t.Fatalf("session cookies = %d", len(response.Result().Cookies()))
	}
}

func TestProxyAuthenticationRejectsUntrustedHeader(t *testing.T) {
	target, current := proxyAuthTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	request.RemoteAddr = "192.0.2.10:12345"
	request.Header.Set("X-Authenticated-User", current.Username)
	request.Header.Set("X-WebFile-Proxy-Token", strings.Repeat("a", 64))
	response := httptest.NewRecorder()

	target.Handler().ServeHTTP(response, request)

	var payload struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.Authenticated || len(response.Result().Cookies()) != 0 {
		t.Fatal("untrusted proxy header authenticated a session")
	}
}

func TestProxyAuthenticationRequiresHeaderAfterSessionCreation(t *testing.T) {
	target, current := proxyAuthTestServer(t)
	bootstrap := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	bootstrap.RemoteAddr = "127.0.0.1:12345"
	bootstrap.Header.Set("X-Authenticated-User", current.Username)
	bootstrap.Header.Set("X-WebFile-Proxy-Token", strings.Repeat("a", 64))
	bootstrapResponse := httptest.NewRecorder()
	target.Handler().ServeHTTP(bootstrapResponse, bootstrap)
	cookies := bootstrapResponse.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("session cookies = %d", len(cookies))
	}

	request := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	request.AddCookie(cookies[0])
	response := httptest.NewRecorder()
	target.Handler().ServeHTTP(response, request)

	var payload struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.Authenticated {
		t.Fatal("local session remained authenticated without the proxy identity header")
	}
}

func TestProxyAuthenticationRejectsDuplicateIdentityHeaders(t *testing.T) {
	target, current := proxyAuthTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("X-WebFile-Proxy-Token", strings.Repeat("a", 64))
	request.Header.Add("X-Authenticated-User", current.Username)
	request.Header.Add("X-Authenticated-User", current.Username)
	response := httptest.NewRecorder()
	target.Handler().ServeHTTP(response, request)

	var payload struct {
		Authenticated bool `json:"authenticated"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.Authenticated {
		t.Fatal("duplicate proxy identity headers authenticated a session")
	}
}
