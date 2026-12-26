package httpserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"webfile/internal/archive"
	"webfile/internal/identity"
	"webfile/internal/launcher"
	"webfile/internal/persistence"
	"webfile/internal/session"
	"webfile/internal/thumbnailsettings"
	"webfile/internal/worker"
)

type MainOptions struct {
	ThumbnailDefaults thumbnailsettings.Settings
	Version           string
	Commit            string
	BuildDate         string
	BasePath          string
	AllowedOrigins    []string
	AuthMode          string
	Authenticate      func(context.Context, string, string) error
	Sessions          *session.Store
	ProxySecret       string
	ProxyUserHeader   string
	TrustedProxies    []netip.Prefix
	LogoutURL         string
	State             *persistence.Store
	Workers           *worker.Manager
	CurrentUser       identity.Identity
	CookieSecure      bool
	LoginMaxAttempts  int
	LoginWindow       time.Duration
	LoginBlock        time.Duration
	ElevationGroups   []string
}

type MainServer struct {
	opts           MainOptions
	mux            *http.ServeMux
	limiter        *loginLimiter
	elevationMu    sync.Mutex
	elevations     map[string][]elevationState
	trustedProxies []netip.Prefix
}

type elevationState struct {
	token    string
	process  *worker.Process
	release  func()
	revoking bool
}

func (state elevationState) active() bool {
	return !state.revoking && state.process != nil && time.Now().Before(state.process.ElevationExpiresAt)
}

func NewMain(opts MainOptions) *MainServer {
	if opts.ThumbnailDefaults.Validate() != nil {
		opts.ThumbnailDefaults = thumbnailsettings.Default()
	}
	opts.BasePath = normalizeBasePath(opts.BasePath)
	s := &MainServer{
		opts:           opts,
		mux:            http.NewServeMux(),
		limiter:        newLoginLimiter(opts.LoginMaxAttempts, opts.LoginWindow, opts.LoginBlock),
		elevations:     make(map[string][]elevationState),
		trustedProxies: append([]netip.Prefix(nil), opts.TrustedProxies...),
	}
	s.routes()
	return s
}

func (s *MainServer) Handler() http.Handler {
	return mountBasePath(s.opts.BasePath, securityHeaders(requestLog(recoverer(s.csrfGuard(s.mux))), s.opts.LogoutURL))
}

func (s *MainServer) routes() {
	s.mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"version":    s.opts.Version,
			"commit":     s.opts.Commit,
			"build_date": s.opts.BuildDate,
		})
	})
	s.mux.HandleFunc("GET /api/session", s.getSession)
	s.mux.HandleFunc("POST /api/login", s.login)
	s.mux.HandleFunc("POST /api/logout", s.logout)
	s.mux.HandleFunc("POST /api/elevation", s.elevate)
	s.mux.HandleFunc("DELETE /api/elevation", s.dropElevation)
	s.mux.HandleFunc("GET /api/preferences", s.getPreferences)
	s.mux.HandleFunc("PUT /api/preferences", s.putPreferences)
	s.mux.HandleFunc("/api/fs/", s.proxyFilesystem)
	s.mux.Handle("/", spaHandler(s.opts.BasePath))
}

func (s *MainServer) getSession(w http.ResponseWriter, r *http.Request) {
	var id identity.Identity
	var csrf string
	var ok bool
	if s.opts.AuthMode == "proxy" {
		externalID, externalOK := s.proxyIdentity(r)
		if externalOK {
			sessionID, sessionCSRF, sessionOK := s.opts.Sessions.Get(r)
			if sessionOK && sessionID.Username == externalID.Username {
				id, csrf, ok = externalID, sessionCSRF, true
			} else {
				if sessionOK {
					if !s.revokeSessionElevation(w, r) {
						return
					}
					if err := s.opts.Sessions.Delete(w, r); err != nil {
						writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not replace session"})
						return
					}
				}
				createdCSRF, err := s.opts.Sessions.Create(w, externalID)
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create session"})
					return
				}
				id, csrf, ok = externalID, createdCSRF, true
			}
		}
	} else {
		id, csrf, ok = s.identityForRequest(r)
	}
	response := map[string]any{
		"authenticated": ok,
		"mode":          s.opts.AuthMode,
	}
	if ok {
		response["user"] = id
		if s.opts.AuthMode == "pam" || s.opts.AuthMode == "proxy" {
			response["csrf_token"] = csrf
			response["elevation_available"] = launcher.ElevationAllowed(id, s.opts.ElevationGroups)
			if state, elevated := s.elevationForRequest(r); elevated {
				response["elevated"] = true
				response["elevation_expires_at"] = state.process.ElevationExpiresAt
			} else {
				response["elevated"] = false
			}
		}
		if s.opts.AuthMode == "proxy" && s.opts.LogoutURL != "" {
			response["logout_url"] = s.opts.LogoutURL
		}
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *MainServer) login(w http.ResponseWriter, r *http.Request) {
	if s.opts.AuthMode != "pam" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password login is disabled"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid credentials"})
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || req.Password == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	if retryAfter := s.limiter.RetryAfter(r, req.Username); retryAfter > 0 {
		seconds := int64((retryAfter + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many login attempts; try again later"})
		return
	}
	if s.opts.Authenticate == nil || s.opts.Authenticate(r.Context(), req.Username, req.Password) != nil {
		s.limiter.Failure(r, req.Username)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	id, err := identity.Lookup(req.Username)
	if err != nil {
		s.limiter.Failure(r, req.Username)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	csrf, err := s.opts.Sessions.Create(w, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create session"})
		return
	}
	s.limiter.Success(r, req.Username)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":       true,
		"mode":                s.opts.AuthMode,
		"user":                id,
		"csrf_token":          csrf,
		"elevation_available": launcher.ElevationAllowed(id, s.opts.ElevationGroups),
		"elevated":            false,
	})
}

func (s *MainServer) logout(w http.ResponseWriter, r *http.Request) {
	if s.opts.AuthMode == "pam" || s.opts.AuthMode == "proxy" {
		if !s.revokeSessionElevation(w, r) {
			return
		}
		if err := s.opts.Sessions.Delete(w, r); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not delete session; try signing out again"})
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *MainServer) proxyFilesystem(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := s.identityForRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if s.opts.AuthMode != "none" && s.proxyUnifiedTasks(w, r, id) {
		return
	}
	if s.opts.AuthMode != "none" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		ctx, release, ok := s.opts.Sessions.Watch(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		defer release()
		r = r.WithContext(ctx)
	}
	process := (*worker.Process)(nil)
	state, elevated := s.elevationForRequest(r)
	scope := r.Header.Get("X-WebFile-Worker-Scope")
	path := r.URL.Path
	scopedOperation := path == "/api/fs/operations" && r.Method == http.MethodPost && scope != ""
	if s.opts.AuthMode != "none" && (scopedOperation || strings.HasPrefix(path, "/api/fs/jobs/") ||
		path == "/api/fs/thumbnails/failures" || strings.HasPrefix(path, "/api/fs/thumbnails/failures/") ||
		path == "/api/fs/thumbnails/jobs" || strings.HasPrefix(path, "/api/fs/thumbnails/jobs/")) {
		expected := "normal"
		if elevated {
			expected = elevationScope(state)
		}
		if scope != expected {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "The background worker changed. Reload its status and try again.", "code": "worker_scope_changed"})
			return
		}
	}
	if elevated {
		process = state.process
		ctx, cancel := context.WithDeadline(r.Context(), process.ElevationExpiresAt)
		defer cancel()
		r = r.WithContext(ctx)
	}
	var err error
	if process == nil {
		process, err = s.opts.Workers.Ensure(r.Context(), id)
	}
	if err != nil {
		slog.Error("filesystem worker unavailable", "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "The file service is currently unavailable. Please try again."})
		return
	}
	s.setWorkerHeaders(r, id.Username, elevated, csrf)
	process.Proxy.ServeHTTP(w, r)
}

func (s *MainServer) setWorkerHeaders(r *http.Request, username string, elevated bool, csrf string) {
	settings := s.opts.State.Preferences(username).Thumbnails
	if settings == nil {
		settings = &s.opts.ThumbnailDefaults
	}
	if elevated {
		elevatedSettings := *settings
		elevatedSettings.ScanVideoThumbnails = false
		settings = &elevatedSettings
	}
	encoded, _ := json.Marshal(settings)
	// Overwrite client input: only validated, persisted preferences reach workers.
	r.Header.Set(thumbnailsettings.Header, string(encoded))
	r.Header.Del("X-WebFile-Proxy-Token")
	r.Header.Del("X-WebFile-Worker-Scope")
	r.Header.Del(folderSizeSessionHeader)
	if r.URL.Path == "/api/fs/dir" || r.URL.Path == "/api/fs/dir/folder-sizes" {
		if s.opts.AuthMode == "none" {
			r.Header.Set(folderSizeSessionHeader, "development")
		} else if csrf != "" {
			r.Header.Set(folderSizeSessionHeader, fmt.Sprintf("%x", sha256.Sum256([]byte(csrf))))
		}
	}
}

func (s *MainServer) elevate(w http.ResponseWriter, r *http.Request) {
	if s.opts.AuthMode != "pam" && s.opts.AuthMode != "proxy" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "filesystem elevation is unavailable"})
		return
	}
	id, csrf, ok := s.identityForRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !launcher.ElevationAllowed(id, s.opts.ElevationGroups) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "filesystem elevation is not authorized"})
		return
	}
	if err := decodeJSON(r, &req); err != nil || req.Password == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	if retryAfter := s.limiter.RetryAfter(r, id.Username); retryAfter > 0 {
		seconds := int64((retryAfter + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many authentication attempts; try again later"})
		return
	}
	process, token, err := s.opts.Workers.Elevate(r.Context(), id, req.Password)
	if err != nil {
		if err.Error() == "invalid credentials" {
			s.limiter.Failure(r, id.Username)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		} else if err.Error() == "user is not allowed to elevate filesystem access" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "filesystem elevation is not authorized"})
		} else {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not start elevated filesystem worker"})
		}
		return
	}
	s.limiter.Success(r, id.Username)
	s.elevationMu.Lock()
	key, ok := s.opts.Sessions.Key(r)
	sessionCtx, release, watching := s.opts.Sessions.Watch(r.WithContext(context.Background()))
	if !ok || !watching {
		s.elevationMu.Unlock()
		_ = s.opts.Workers.DropElevation(context.Background(), token)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	grant := elevationState{token: token, process: process, release: release}
	previous := s.registerElevationLocked(key, grant)
	s.elevationMu.Unlock()
	if process.TaskProxy != nil {
		go s.observeElevatedTasks(sessionCtx, key, grant)
	}
	go func() {
		<-sessionCtx.Done()
		if err := s.dropElevationForKey(key, token); err != nil {
			slog.Warn("revoke expired session elevation", "err", err)
		}
	}()
	if previous.token != "" {
		if err := s.stopElevation(key, previous); err != nil {
			slog.Warn("revoke replaced elevation", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":        true,
		"mode":                 s.opts.AuthMode,
		"user":                 id,
		"csrf_token":           csrf,
		"elevation_available":  true,
		"elevated":             true,
		"elevation_expires_at": process.ElevationExpiresAt,
	})
}

func (s *MainServer) registerElevationLocked(key string, state elevationState) elevationState {
	grants := s.elevations[key]
	var replaced elevationState
	if last := len(grants) - 1; last >= 0 && grants[last].active() {
		replaced = grants[last]
		grants[last].revoking = true
	}
	// An expired worker may still be finishing transfers when the user elevates again.
	s.elevations[key] = append(grants, state)
	return replaced
}

func (s *MainServer) dropElevation(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.identityForRequest(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	key, ok := s.opts.Sessions.Key(r)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.elevationMu.Lock()
	grants := slices.Clone(s.elevations[key])
	s.elevationMu.Unlock()
	if scope := r.Header.Get("X-WebFile-Elevation-Scope"); len(grants) != 0 && scope != "" && scope != elevationScope(grants[len(grants)-1]) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Elevated access changed. Check the current tasks before stopping them.", "code": "elevation_changed"})
		return
	}
	if r.Header.Get("X-WebFile-Elevation-Idle-Only") == "1" && !s.sealIdleElevations(w, r, key, grants) {
		return
	}
	// Grants registered after the snapshot are outside this confirmation.
	if err := s.dropSelectedElevations(key, grants); err != nil {
		slog.Warn("revoke elevated filesystem worker", "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not stop elevated work. Try dropping elevated access again."})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func elevationScope(grant elevationState) string {
	if grant.process == nil || grant.process.ElevationExpiresAt.IsZero() {
		return "none"
	}
	return grant.process.ElevationExpiresAt.Format(time.RFC3339Nano)
}

func (s *MainServer) sealIdleElevations(w http.ResponseWriter, r *http.Request, key string, grants []elevationState) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	// The currently authorized grant is last. Seal it only after checking
	// older workers. An older worker may still be finishing a transfer.
	for _, grant := range grants {
		sealed, err := grant.process.SealIdleElevation(ctx)
		if sealed {
			continue
		}
		code, message := "elevated_work_running", "Elevated work is still in progress."
		if err != nil {
			if finished, err := s.collectElevatedHistory(ctx, key, grant); finished && err == nil {
				continue
			}
			code, message = "elevated_work_unconfirmed", "Could not check for running elevated tasks."
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": message, "code": code})
		return false
	}
	return true
}

func (s *MainServer) elevationForRequest(r *http.Request) (elevationState, bool) {
	if s.opts.AuthMode != "pam" && s.opts.AuthMode != "proxy" {
		return elevationState{}, false
	}
	key, ok := s.opts.Sessions.Key(r)
	if !ok {
		return elevationState{}, false
	}
	s.elevationMu.Lock()
	defer s.elevationMu.Unlock()
	grants := s.elevations[key]
	// Retain the grant for explicit revocation while its worker finishes transfers.
	if last := len(grants) - 1; last >= 0 && grants[last].active() {
		return grants[last], true
	}
	return elevationState{}, false
}

func (s *MainServer) revokeSessionElevation(w http.ResponseWriter, r *http.Request) bool {
	key, ok := s.opts.Sessions.Key(r)
	if ok {
		if err := s.dropElevationForKey(key, ""); err != nil {
			slog.Warn("revoke elevated filesystem worker", "err", err)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not stop elevated work. Try dropping elevated access again."})
			return false
		}
	}
	return true
}

func (s *MainServer) dropElevationForKey(key, token string) error {
	return s.dropMatchingElevations(key, func(grant elevationState) bool { return token == "" || grant.token == token })
}

func (s *MainServer) dropSelectedElevations(key string, grants []elevationState) error {
	return s.dropMatchingElevations(key, func(grant elevationState) bool {
		return slices.ContainsFunc(grants, func(selected elevationState) bool { return grant.token == selected.token })
	})
}

func (s *MainServer) dropMatchingElevations(key string, matches func(elevationState) bool) error {
	s.elevationMu.Lock()
	var pending []elevationState
	for index, grant := range s.elevations[key] {
		if matches(grant) {
			s.elevations[key][index].revoking = true
			pending = append(pending, grant)
		}
	}
	s.elevationMu.Unlock()
	results := make([]error, len(pending))
	var revoked sync.WaitGroup
	for index, grant := range pending {
		revoked.Go(func() { results[index] = s.stopElevation(key, grant) })
	}
	revoked.Wait()
	return errors.Join(results...)
}

func (s *MainServer) stopElevation(key string, state elevationState) error {
	if err := s.opts.Workers.DropElevation(context.Background(), state.token); err != nil {
		return err
	}
	if state.process != nil && state.process.TaskProxy != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		// A later snapshot can finish collecting history if this read fails.
		if _, err := s.collectElevatedHistory(ctx, key, state); err != nil {
			slog.Warn("collect stopped elevated task history", "err", err)
		}
		return nil
	}
	s.removeElevation(key, state.token)
	return nil
}

func (s *MainServer) removeElevation(key, token string) {
	s.elevationMu.Lock()
	grants := s.elevations[key]
	for index, grant := range grants {
		if grant.token == token {
			grants = slices.Delete(grants, index, index+1)
			if len(grants) == 0 {
				delete(s.elevations, key)
			} else {
				s.elevations[key] = grants
			}
			s.elevationMu.Unlock()
			if grant.release != nil {
				grant.release()
			}
			return
		}
	}
	s.elevationMu.Unlock()
}

func (s *MainServer) identityForRequest(r *http.Request) (identity.Identity, string, bool) {
	if s.opts.AuthMode == "none" {
		return s.opts.CurrentUser, "", true
	}
	id, csrf, ok := s.opts.Sessions.Get(r)
	if !ok || s.opts.AuthMode != "proxy" {
		return id, csrf, ok
	}
	externalID, externalOK := s.proxyIdentity(r)
	if !externalOK || externalID.Username != id.Username {
		return identity.Identity{}, "", false
	}
	return externalID, csrf, true
}

func (s *MainServer) proxyIdentity(r *http.Request) (identity.Identity, bool) {
	credentials := r.Header.Values("X-WebFile-Proxy-Token")
	if s.opts.AuthMode != "proxy" || !s.isTrustedProxy(r.RemoteAddr) || len(s.opts.ProxySecret) != 64 || len(credentials) != 1 || subtle.ConstantTimeCompare([]byte(credentials[0]), []byte(s.opts.ProxySecret)) != 1 {
		return identity.Identity{}, false
	}
	values := r.Header.Values(s.opts.ProxyUserHeader)
	if len(values) != 1 {
		return identity.Identity{}, false
	}
	username := strings.TrimSpace(values[0])
	if username == "" || username != values[0] || strings.ContainsAny(username, "\r\n,") {
		return identity.Identity{}, false
	}
	id, err := identity.Lookup(username)
	if err != nil {
		return identity.Identity{}, false
	}
	return id, true
}

func (s *MainServer) isTrustedProxy(remoteAddress string) bool {
	host, _, err := net.SplitHostPort(remoteAddress)
	if err != nil {
		host = remoteAddress
	}
	address, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	address = address.Unmap()
	for _, prefix := range s.trustedProxies {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func (s *MainServer) getPreferences(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.identityForRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	prefs := s.opts.State.Preferences(id.Username)
	if prefs.CompressDefaultFormat == "" {
		prefs.CompressDefaultFormat = archive.DefaultCompressionFormat
	}
	if prefs.Thumbnails == nil {
		defaults := s.opts.ThumbnailDefaults
		prefs.Thumbnails = &defaults
	}
	writeJSON(w, http.StatusOK, prefs)
}

func (s *MainServer) putPreferences(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.identityForRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	var prefs persistence.Preferences
	if err := decodeJSON(r, &prefs); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if prefs.SortField != "" && prefs.SortField != "name" && prefs.SortField != "size" && prefs.SortField != "modified" && prefs.SortField != "type" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid sort field"})
		return
	}
	if prefs.SortDirection != "" && prefs.SortDirection != "asc" && prefs.SortDirection != "desc" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid sort direction"})
		return
	}
	if prefs.ViewMode != "" && prefs.ViewMode != "list" && prefs.ViewMode != "grid" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "view_mode must be list or grid"})
		return
	}
	if prefs.GridSize != "" && prefs.GridSize != "small" && prefs.GridSize != "medium" && prefs.GridSize != "large" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "grid_size must be small, medium or large"})
		return
	}
	if prefs.Theme != "" && prefs.Theme != "system" && prefs.Theme != "dark" && prefs.Theme != "light" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "theme must be system, dark or light"})
		return
	}
	if prefs.EditorFontSize != 0 && (prefs.EditorFontSize < 10 || prefs.EditorFontSize > 28) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "editor_font_size must be between 10 and 28"})
		return
	}
	if prefs.EditorToolbar != "" && prefs.EditorToolbar != "compact" && prefs.EditorToolbar != "rich" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "editor_toolbar must be compact or rich"})
		return
	}
	if prefs.CopyChunkMiB != 0 && prefs.CopyChunkMiB != 1 && prefs.CopyChunkMiB != 4 && prefs.CopyChunkMiB != 16 && prefs.CopyChunkMiB != 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "copy_chunk_mib must be 1, 4, 16 or 64"})
		return
	}
	if prefs.CompressDefaultFormat == "" {
		prefs.CompressDefaultFormat = archive.DefaultCompressionFormat
	}
	if !archive.IsCompressionFormat(prefs.CompressDefaultFormat) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "compress_default_format must be zip, 7z, tar or tar.gz"})
		return
	}
	if prefs.ExtractExistingFiles != "" && prefs.ExtractExistingFiles != "skip" && prefs.ExtractExistingFiles != "overwrite" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "extract_existing_files must be skip or overwrite"})
		return
	}
	if prefs.Thumbnails != nil {
		if err := prefs.Thumbnails.Validate(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	previous := s.opts.State.Preferences(id.Username).Thumbnails
	if err := s.opts.State.SetPreferences(id.Username, prefs); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save preferences"})
		return
	}
	settings := prefs.Thumbnails
	if previous == nil {
		previous = &s.opts.ThumbnailDefaults
	}
	if settings == nil {
		settings = &s.opts.ThumbnailDefaults
	}
	if (previous.VideosEnabled && previous.ScanVideoThumbnails) != (settings.VideosEnabled && settings.ScanVideoThumbnails) {
		if err := s.applyThumbnailSettings(r.Context(), id, *settings); err != nil {
			slog.Warn("could not update background thumbnail scanning in account worker", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, prefs)
}

func (s *MainServer) applyThumbnailSettings(ctx context.Context, id identity.Identity, settings thumbnailsettings.Settings) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	process, err := s.opts.Workers.Ensure(ctx, id)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://worker/internal/health", nil)
	if err != nil {
		return err
	}
	encoded, _ := json.Marshal(settings)
	request.Header.Set(thumbnailsettings.Header, string(encoded))
	response, err := process.Proxy.Transport.RoundTrip(request)
	if err != nil {
		return err
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("worker returned %s", response.Status)
	}
	return nil
}

func (s *MainServer) csrfGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isMutation(r.Method) {
			if !sameOriginRequest(r, s.opts.AllowedOrigins) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request refused"})
				return
			}
			if s.opts.AuthMode != "none" && r.URL.Path != "/api/login" && !s.opts.Sessions.VerifyCSRF(r) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid csrf token"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isMutation(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func sameOriginRequest(r *http.Request, allowedOrigins []string) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if len(allowedOrigins) > 0 {
		actual := strings.ToLower(u.Scheme + "://" + u.Host)
		for _, allowed := range allowedOrigins {
			if subtle.ConstantTimeCompare([]byte(actual), []byte(strings.ToLower(allowed))) == 1 {
				return true
			}
		}
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(u.Host)), []byte(strings.ToLower(r.Host))) == 1
}

func securityHeaders(next http.Handler, logoutURL string) http.Handler {
	formSources := "'self'"
	if target, err := url.Parse(logoutURL); err == nil && target.Scheme == "https" && target.Host != "" {
		formSources += " https://" + target.Host
	}
	policy := "default-src 'self'; script-src 'self'; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' blob:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action " + formSources + "; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}
