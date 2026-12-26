//go:build linux

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"webfile/internal/config"
	"webfile/internal/identity"
	"webfile/internal/launcher"
	"webfile/internal/operations"
	"webfile/internal/thumbnailcache"
)

type Process struct {
	Identity   identity.Identity
	Socket     string
	Cmd        *exec.Cmd
	Proxy      *httputil.ReverseProxy
	TaskProxy  *httputil.ReverseProxy
	remote     bool
	cacheToken string
	done       <-chan struct{}

	ElevationExpiresAt time.Time
}

type Manager struct {
	mu             sync.Mutex
	workers        map[uint32]*Process
	starting       map[uint32]chan struct{}
	elevatedTokens map[string]string
	executable     string
	configPath     string
	workerDir      string
	localStateDir  string
	launcherSocket string
	cacheSocket    string
	cacheAuth      *thumbnailcache.Authorizer
	closed         bool
}

func NewManager(executable, configPath, workerDir, launcherSocket, cacheSocket string, cacheAuth *thumbnailcache.Authorizer) *Manager {
	return &Manager{
		workers:        map[uint32]*Process{},
		starting:       make(map[uint32]chan struct{}),
		elevatedTokens: make(map[string]string),
		executable:     executable,
		configPath:     configPath,
		workerDir:      workerDir,
		launcherSocket: launcherSocket,
		cacheSocket:    cacheSocket,
		cacheAuth:      cacheAuth,
	}
}

// SetLocalStateDir configures an isolated development state directory before serving requests.
func (m *Manager) SetLocalStateDir(path string) {
	m.localStateDir = path
}

func (m *Manager) Ensure(ctx context.Context, id identity.Identity) (*Process, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, errors.New("worker manager is closed")
		}
		if pending := m.starting[id.UID]; pending != nil {
			m.mu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		pending := make(chan struct{})
		m.starting[id.UID] = pending
		previous := m.workers[id.UID]
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			delete(m.starting, id.UID)
			close(pending)
			m.mu.Unlock()
		}()
		return m.ensureWorker(ctx, id, previous)
	}
}

func (m *Manager) ensureWorker(ctx context.Context, id identity.Identity, previous *Process) (*Process, error) {
	if previous.alive() {
		return previous, nil
	}
	m.mu.Lock()
	if previous != nil && m.workers[id.UID] == previous {
		m.cacheAuth.Revoke(previous.cacheToken)
		delete(m.workers, id.UID)
	}
	m.mu.Unlock()
	cacheToken, err := m.issueCacheCapability(id, false)
	if err != nil {
		return nil, fmt.Errorf("issue thumbnail cache capability: %w", err)
	}

	var p *Process
	if uint32(os.Geteuid()) != id.UID && os.Geteuid() != 0 {
		p, err = m.startViaLauncher(ctx, id, cacheToken)
	} else {
		p, err = m.startLocal(ctx, id, cacheToken)
	}
	if err != nil {
		m.cacheAuth.Revoke(cacheToken)
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || (p.Cmd != nil && !p.alive()) {
		m.cacheAuth.Revoke(cacheToken)
		if m.closed && p.Cmd != nil && p.alive() {
			_ = p.Cmd.Process.Signal(syscall.SIGTERM)
		}
		return nil, errors.New("worker is unavailable after startup")
	}
	p.cacheToken = cacheToken
	m.workers[id.UID] = p
	return p, nil
}

func (m *Manager) Elevate(ctx context.Context, id identity.Identity, password string) (*Process, string, error) {
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, "", errors.New("worker manager is closed")
	}
	if m.launcherSocket == "" {
		return nil, "", errors.New("filesystem elevation requires the privileged launcher")
	}
	token, err := launcher.RandomElevationToken()
	if err != nil {
		return nil, "", fmt.Errorf("create elevation capability: %w", err)
	}
	cacheToken, err := m.issueCacheCapability(id, true)
	if err != nil {
		return nil, "", fmt.Errorf("issue elevated thumbnail cache capability: %w", err)
	}
	socket, expiresAt, err := launcher.ClientElevate(ctx, m.launcherSocket, id.Username, password, token, cacheToken)
	if err != nil {
		m.cacheAuth.Revoke(cacheToken)
		return nil, "", err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.cacheAuth.Revoke(cacheToken)
		_ = launcher.ClientDropElevation(ctx, m.launcherSocket, token)
		return nil, "", errors.New("worker manager is closed")
	}
	m.elevatedTokens[token] = cacheToken
	m.mu.Unlock()
	return &Process{Identity: id, Socket: socket, Proxy: proxyForSocket(socket),
		TaskProxy: proxyForSocket(launcher.ElevationTaskSocket(socket)), ElevationExpiresAt: expiresAt, remote: true}, token, nil
}

func (m *Manager) ElevationHistory(ctx context.Context, token string) ([]operations.Operation, bool, error) {
	return launcher.ClientElevationHistory(ctx, m.launcherSocket, token)
}

func (m *Manager) ForgetElevationHistory(ctx context.Context, token string) error {
	m.releaseElevationCache(token)
	return launcher.ClientForgetElevationHistory(ctx, m.launcherSocket, token)
}

func (p *Process) Tasks(ctx context.Context, query string) ([]operations.Operation, error) {
	proxy, path := p.Proxy, "/api/fs/operations"
	if p.TaskProxy != nil {
		proxy, path = p.TaskProxy, "/internal/tasks"
	}
	if proxy == nil || proxy.Transport == nil {
		return nil, errors.New("task service unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://worker"+path, nil)
	if err != nil {
		return nil, err
	}
	req.URL.RawQuery = query
	res, err := proxy.Transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("worker task request returned %d", res.StatusCode)
	}
	var snapshot struct {
		Operations []operations.Operation `json:"operations"`
	}
	err = json.NewDecoder(res.Body).Decode(&snapshot)
	return snapshot.Operations, err
}

func (p *Process) SealIdleElevation(ctx context.Context) (bool, error) {
	if p.TaskProxy == nil || p.TaskProxy.Transport == nil {
		return false, errors.New("elevated task service unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://worker/internal/tasks/seal-if-idle", nil)
	if err != nil {
		return false, err
	}
	res, err := p.TaskProxy.Transport.RoundTrip(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent:
		return true, nil
	case http.StatusConflict:
		return false, nil
	default:
		return false, fmt.Errorf("worker idle check returned %d", res.StatusCode)
	}
}

func (m *Manager) DropElevation(ctx context.Context, token string) error {
	if token == "" || m.launcherSocket == "" {
		return nil
	}
	err := launcher.ClientDropElevation(ctx, m.launcherSocket, token)
	if err == nil {
		m.releaseElevationCache(token)
	}
	return err
}

func (m *Manager) releaseElevationCache(token string) {
	m.mu.Lock()
	cacheToken := m.elevatedTokens[token]
	delete(m.elevatedTokens, token)
	m.mu.Unlock()
	if cacheToken != "" {
		m.cacheAuth.Revoke(cacheToken)
	}
}

func (m *Manager) issueCacheCapability(id identity.Identity, elevated bool) (string, error) {
	cfg, err := config.Load(m.configPath)
	if err != nil {
		return "", err
	}
	roots, err := cfg.RootsForUser(id.Username, id.Home)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(roots))
	for _, root := range roots {
		keys = append(keys, thumbnailcache.RootKey(root.Name, root.Path, root.ExcludedNames, root.ExcludedPaths))
	}
	uid := id.UID
	authority := "normal"
	if elevated {
		uid = 0
		authority = "elevated"
	}
	return m.cacheAuth.IssueScoped(uid, fmt.Sprintf("%d:%s:%s", id.UID, id.Username, authority), keys)
}

func (p *Process) alive() bool {
	if p == nil {
		return false
	}
	if p.Cmd != nil {
		select {
		case <-p.done:
			return false
		default:
			return p.Cmd.Process != nil
		}
	}
	conn, err := net.DialTimeout("unix", p.Socket, 100*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	var first error
	for uid, p := range m.workers {
		m.cacheAuth.Revoke(p.cacheToken)
		if p.Cmd != nil && p.alive() {
			if err := p.Cmd.Process.Signal(syscall.SIGTERM); err != nil && first == nil {
				first = err
			}
		}
		delete(m.workers, uid)
	}
	elevated := m.elevatedTokens
	m.elevatedTokens = nil
	m.mu.Unlock()

	var revocations sync.WaitGroup
	for token, cacheToken := range elevated {
		m.cacheAuth.Revoke(cacheToken)
		revocations.Go(func() {
			if err := launcher.ClientDropElevation(context.Background(), m.launcherSocket, token); err != nil {
				slog.Warn("revoke elevated filesystem worker on shutdown", "err", err)
			}
		})
	}
	revocations.Wait()
	return first
}

func (m *Manager) startViaLauncher(ctx context.Context, id identity.Identity, cacheToken string) (*Process, error) {
	if m.launcherSocket == "" {
		return nil, errors.New("broker is unprivileged and no launcher socket is configured")
	}
	socket, err := launcher.ClientEnsure(ctx, m.launcherSocket, id.Username, cacheToken)
	if err != nil {
		return nil, fmt.Errorf("start worker via launcher: %w", err)
	}
	return &Process{Identity: id, Socket: socket, Proxy: proxyForSocket(socket), remote: true}, nil
}

func (m *Manager) startLocal(ctx context.Context, id identity.Identity, cacheToken string) (*Process, error) {
	uid, gid, err := id.OwnershipIDs()
	if err != nil {
		return nil, err
	}
	if m.executable == "" {
		return nil, errors.New("worker executable is empty")
	}
	if err := os.MkdirAll(m.workerDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.Chmod(m.workerDir, 0o755); err != nil {
		return nil, err
	}
	userDir := filepath.Join(m.workerDir, strconv.FormatUint(uint64(id.UID), 10))
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(userDir, 0o700); err != nil {
		return nil, err
	}
	if uint32(os.Geteuid()) != id.UID {
		if err := os.Chown(userDir, uid, gid); err != nil {
			return nil, fmt.Errorf("chown worker dir: %w", err)
		}
	}
	socket := filepath.Join(userDir, "worker.sock")
	_ = os.Remove(socket)

	args := []string{
		"worker",
		"-config", m.configPath,
		"-socket", socket,
		"-username", id.Username,
		"-home", id.Home,
		"-thumbnail-cache-socket", m.cacheSocket,
		"-thumbnail-cache-token", cacheToken,
	}
	if m.localStateDir != "" {
		args = append(args, "-state-dir", m.localStateDir)
	}
	cmd := exec.Command(m.executable, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Dir = id.Home
	cmd.Env = append(os.Environ(), "HOME="+id.Home, "USER="+id.Username, "LOGNAME="+id.Username)
	if uint32(os.Geteuid()) != id.UID {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: id.UID, Gid: id.GID, Groups: id.Groups},
		}
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start worker for %s: %w", id.Username, err)
	}
	if err := waitForSocket(ctx, socket, cmd, 5*time.Second); err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, err
	}

	done := make(chan struct{})
	p := &Process{Identity: id, Socket: socket, Cmd: cmd, Proxy: proxyForSocket(socket), done: done}
	go func(uid uint32, process *Process) {
		_ = cmd.Wait()
		close(done)
		m.mu.Lock()
		defer m.mu.Unlock()
		if current := m.workers[uid]; current == process {
			m.cacheAuth.Revoke(process.cacheToken)
			delete(m.workers, uid)
		}
	}(id.UID, p)
	return p, nil
}

func proxyForSocket(socket string) *httputil.ReverseProxy {
	transport := &http.Transport{
		DisableCompression: false,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	target, _ := url.Parse("http://worker")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	proxy.FlushInterval = -1
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.Error("filesystem worker request failed", "err", err)
		http.Error(w, "The file service is currently unavailable. Please try again.", http.StatusBadGateway)
	}
	return proxy
}

func waitForSocket(ctx context.Context, socket string, cmd *exec.Cmd, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("worker did not create %s within %s", socket, timeout)
		case <-ticker.C:
			if cmd.ProcessState != nil {
				return errors.New("worker exited before becoming ready")
			}
			conn, err := net.DialTimeout("unix", socket, 100*time.Millisecond)
			if err == nil {
				_ = conn.Close()
				return nil
			}
		}
	}
}
