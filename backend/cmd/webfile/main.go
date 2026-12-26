package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"webfile/internal/archive"
	"webfile/internal/auth"
	"webfile/internal/config"
	"webfile/internal/filesystem"
	"webfile/internal/foldersizecache"
	"webfile/internal/httpserver"
	"webfile/internal/identity"
	"webfile/internal/launcher"
	"webfile/internal/operations"
	"webfile/internal/persistence"
	"webfile/internal/session"
	"webfile/internal/thumbnailcache"
	"webfile/internal/watch"
	"webfile/internal/worker"
)

var (
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	if len(os.Args) < 2 {
		serve(os.Args[1:])
		return
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:])
	case "worker":
		workerMain(os.Args[2:])
	case "launcher":
		launcherMain(os.Args[2:])
	case "version", "--version", "-version":
		fmt.Printf("webfile %s (commit %s, built %s)\n", version, commit, buildDate)
	default:
		serve(os.Args[1:])
	}
}

func serve(args []string) {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	configPath := flags.String("config", "webfile.json", "path to configuration file")
	httpAddress := flags.String("http", "", "HTTP listen address, overriding config listen")
	host := flags.String("host", "", "listen host, overriding the configured host")
	port := flags.Int("port", 0, "listen port, overriding the configured port")
	publicURL := flags.String("public-url", "", "externally visible URL; derives base path and allowed origin")
	basePath := flags.String("base-path", "", "externally visible URL path prefix")
	var origins stringListFlag
	flags.Var(&origins, "origins", "allowed browser origin; repeat or provide a comma-separated list")
	_ = flags.Parse(args)

	absConfig, err := filepath.Abs(*configPath)
	fatalIf(err, "resolve config path")
	cfg, err := config.Load(absConfig)
	fatalIf(err, "configuration failed")
	cfg.Listen, err = resolveListenAddress(cfg.Listen, *httpAddress, *host, *port)
	fatalIf(err, "invalid listener configuration")
	normalizedPublicURL, mountPath, allowedOrigins, err := resolvePublicAddress(*publicURL, *basePath, origins)
	fatalIf(err, "invalid public URL configuration")
	fatalIf(validateBuildConfig(cfg), "configuration is incompatible with this "+buildMode+" build")

	trustedProxies := make([]netip.Prefix, 0, len(cfg.Auth.TrustedProxies))
	for _, value := range cfg.Auth.TrustedProxies {
		prefix, err := netip.ParsePrefix(value)
		fatalIf(err, "invalid auth.trusted_proxies")
		trustedProxies = append(trustedProxies, prefix)
	}

	ttl, err := time.ParseDuration(cfg.Auth.SessionTTL)
	fatalIf(err, "invalid auth.session_ttl")
	if ttl <= 0 {
		fatalIf(errors.New("auth.session_ttl must be greater than zero"), "configuration failed")
	}
	loginWindow, err := time.ParseDuration(cfg.Auth.LoginWindow)
	fatalIf(err, "invalid auth.login_window")
	loginBlock, err := time.ParseDuration(cfg.Auth.LoginBlock)
	fatalIf(err, "invalid auth.login_block")
	elevationTTL, err := time.ParseDuration(cfg.Auth.ElevationTTL)
	fatalIf(err, "invalid auth.elevation_ttl")
	if elevationTTL <= 0 {
		fatalIf(errors.New("auth.elevation_ttl must be greater than zero"), "configuration failed")
	}
	if cfg.Auth.Mode == "pam" && !auth.PAMAvailable() {
		fatalIf(errors.New("auth.mode is pam but PAM support is not compiled in; rebuild with CGO_ENABLED=1 and -tags pam"), "authentication unavailable")
	}

	proxySecret := ""
	if cfg.Auth.Mode == "proxy" {
		proxySecret, err = auth.LoadProxySecret(cfg.Auth.ProxySecretFile)
		fatalIf(err, "invalid proxy credential configuration")
	}
	state, err := persistence.Open(filepath.Join(cfg.Runtime.DataDir, "state.json"))
	fatalIf(err, "open persistent state")
	sessions := session.New(ttl, cfg.Auth.CookieSecure, state)
	_ = sessions.Sweep()

	executable, err := os.Executable()
	fatalIf(err, "resolve executable")
	cacheStore, err := thumbnailcache.Open(cfg.Thumbnails.CacheDir, cfg.Thumbnails.CacheMaxBytes)
	fatalIf(err, "open thumbnail cache")
	defer cacheStore.Close()
	cacheAuthorizer := thumbnailcache.NewAuthorizer()
	cacheListener, err := thumbnailcache.Listen(cfg.Thumbnails.CacheSocket)
	fatalIf(err, "listen for thumbnail cache workers")
	scanBudget := thumbnailcache.NewScanBudget(cfg.Thumbnails.ScanEntriesPerSecond)
	sizeBudget := thumbnailcache.NewScanBudget(cfg.FolderSizes.RefreshEntriesPerSecond)
	cacheServer := &http.Server{Handler: cacheAuthorizer.Handler(scanBudget.Handler(sizeBudget.FolderSizeHandler(cacheStore.Handler()))), ConnContext: thumbnailcache.ConnContext, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := cacheServer.Serve(cacheListener); err != nil && err != http.ErrServerClosed {
			slog.Error("thumbnail cache server stopped", slog.String("err", err.Error()))
		}
	}()
	defer func() {
		_ = cacheServer.Close()
		_ = os.Remove(cfg.Thumbnails.CacheSocket)
	}()

	workerManager := worker.NewManager(executable, absConfig, cfg.Runtime.WorkerDir, cfg.Runtime.LauncherSocket, cfg.Thumbnails.CacheSocket, cacheAuthorizer)
	if cfg.Auth.Mode == "none" {
		if stateDir := os.Getenv("WEBFILE_DEV_WORKER_STATE_DIR"); stateDir != "" {
			if !filepath.IsAbs(stateDir) {
				fatalIf(errors.New("WEBFILE_DEV_WORKER_STATE_DIR must be absolute"), "configure development worker state")
			}
			workerManager.SetLocalStateDir(stateDir)
		}
	}
	defer workerManager.Close()

	currentIdentity, err := identity.Current()
	fatalIf(err, "resolve current user")
	mainServer := httpserver.NewMain(httpserver.MainOptions{
		ThumbnailDefaults: cfg.Thumbnails.GenerationSettings(),
		Version:           version,
		Commit:            commit,
		BuildDate:         buildDate,
		BasePath:          mountPath,
		AllowedOrigins:    allowedOrigins,
		AuthMode:          cfg.Auth.Mode,
		Authenticate: func(ctx context.Context, username, password string) error {
			return launcher.ClientAuthenticate(ctx, cfg.Runtime.LauncherSocket, username, password)
		},
		Sessions:         sessions,
		ProxyUserHeader:  cfg.Auth.UserHeader,
		ProxySecret:      proxySecret,
		TrustedProxies:   trustedProxies,
		LogoutURL:        cfg.Auth.LogoutURL,
		State:            state,
		Workers:          workerManager,
		CurrentUser:      currentIdentity,
		CookieSecure:     cfg.Auth.CookieSecure,
		LoginMaxAttempts: cfg.Auth.LoginMaxAttempts,
		LoginWindow:      loginWindow,
		LoginBlock:       loginBlock,
		ElevationGroups:  cfg.Auth.ElevationGroups,
	})

	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mainServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sessions.Sweep()
			}
		}
	}()

	slog.Info("webfile listening", slog.String("address", cfg.Listen), slog.String("public_url", normalizedPublicURL), slog.String("base_path", mountPath), slog.String("auth", cfg.Auth.Mode), slog.String("build_mode", buildMode), slog.String("version", version))
	if err := serveConfigured(httpServer, cfg); err != nil && err != http.ErrServerClosed {
		fatalIf(err, "server stopped")
	}
}

type stringListFlag []string

func (values *stringListFlag) String() string {
	return strings.Join(*values, ",")
}

func (values *stringListFlag) Set(value string) error {
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			return errors.New("origin cannot be empty")
		}
		*values = append(*values, item)
	}
	return nil
}

func resolveListenAddress(configured, httpAddress, host string, port int) (string, error) {
	if httpAddress != "" && (host != "" || port != 0) {
		return "", errors.New("--http cannot be combined with --host or --port")
	}
	if httpAddress != "" {
		if err := validateListenAddress(httpAddress); err != nil {
			return "", err
		}
		return httpAddress, nil
	}
	configuredHost, configuredPort, err := net.SplitHostPort(configured)
	if err != nil {
		return "", fmt.Errorf("configured listen address: %w", err)
	}
	if host != "" {
		configuredHost = strings.Trim(strings.TrimSpace(host), "[]")
		if configuredHost == "" {
			return "", errors.New("--host cannot be empty")
		}
	}
	if port != 0 {
		if port < 1 || port > 65535 {
			return "", errors.New("--port must be between 1 and 65535")
		}
		configuredPort = strconv.Itoa(port)
	}
	resolved := net.JoinHostPort(configuredHost, configuredPort)
	if err := validateListenAddress(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func validateListenAddress(address string) error {
	_, portValue, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portValue)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("listen port must be between 1 and 65535")
	}
	return nil
}

func resolvePublicAddress(publicURL, basePath string, origins []string) (string, string, []string, error) {
	publicURL = strings.TrimSpace(publicURL)
	basePath = strings.TrimSpace(basePath)
	if publicURL != "" && (basePath != "" || len(origins) > 0) {
		return "", "", nil, errors.New("--public-url cannot be combined with --base-path or --origins")
	}
	if publicURL != "" {
		parsed, err := url.Parse(publicURL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", "", nil, errors.New("--public-url must be an absolute HTTP(S) URL without credentials, query or fragment")
		}
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return "", "", nil, errors.New("--public-url scheme must be http or https")
		}
		mountPath, err := normalizeMountPath(parsed.Path)
		if err != nil {
			return "", "", nil, err
		}
		parsed.Path = mountPath
		if mountPath == "/" {
			parsed.Path = ""
		}
		parsed.RawPath = ""
		origin := parsed.Scheme + "://" + parsed.Host
		return strings.TrimSuffix(parsed.String(), "/"), mountPath, []string{origin}, nil
	}

	mountPath, err := normalizeMountPath(basePath)
	if err != nil {
		return "", "", nil, err
	}
	normalizedOrigins := make([]string, 0, len(origins))
	for _, origin := range origins {
		normalized, err := normalizeOrigin(origin)
		if err != nil {
			return "", "", nil, err
		}
		normalizedOrigins = append(normalizedOrigins, normalized)
	}
	return "", mountPath, normalizedOrigins, nil
}

func normalizeMountPath(value string) (string, error) {
	if value == "" || value == "/" {
		return "/", nil
	}
	if !strings.HasPrefix(value, "/") || strings.ContainsAny(value, "?#\\") {
		return "", errors.New("--base-path must be an absolute URL path")
	}
	cleaned := path.Clean(value)
	if cleaned == "." {
		return "/", nil
	}
	return "/" + strings.Trim(cleaned, "/"), nil
}

func normalizeOrigin(value string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("invalid origin %q", value)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("origin %q must use http or https", value)
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

func launcherMain(args []string) {
	flags := flag.NewFlagSet("launcher", flag.ExitOnError)
	configPath := flags.String("config", "webfile.json", "path to configuration file")
	_ = flags.Parse(args)
	if os.Geteuid() != 0 {
		fatalIf(errors.New("launcher must run as root"), "launcher configuration failed")
	}
	absConfig, err := filepath.Abs(*configPath)
	fatalIf(err, "resolve config path")
	cfg, err := config.Load(absConfig)
	fatalIf(err, "launcher configuration failed")
	fatalIf(validateBuildConfig(cfg), "launcher configuration is incompatible with this "+buildMode+" build")
	elevationTTL, err := time.ParseDuration(cfg.Auth.ElevationTTL)
	fatalIf(err, "invalid auth.elevation_ttl")
	if elevationTTL <= 0 {
		fatalIf(errors.New("auth.elevation_ttl must be greater than zero"), "launcher configuration failed")
	}
	executable, err := os.Executable()
	fatalIf(err, "resolve executable")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := launcher.Server{
		Executable:      executable,
		ConfigPath:      absConfig,
		SocketPath:      cfg.Runtime.LauncherSocket,
		WorkerDir:       cfg.Runtime.WorkerDir,
		BrokerGroup:     cfg.Runtime.LauncherGroup,
		MinUserUID:      cfg.Runtime.MinUserUID,
		PAMService:      cfg.Auth.PAMService,
		CacheSocket:     cfg.Thumbnails.CacheSocket,
		ElevationTTL:    elevationTTL,
		ElevationGroups: cfg.Auth.ElevationGroups,
	}
	slog.Info("worker launcher ready", slog.String("socket", cfg.Runtime.LauncherSocket))
	fatalIf(srv.Serve(ctx), "launcher stopped")
}

func workerMain(args []string) {
	flags := flag.NewFlagSet("worker", flag.ExitOnError)
	configPath := flags.String("config", "webfile.json", "path to configuration file")
	socketPath := flags.String("socket", "", "unix socket path")
	username := flags.String("username", "", "linux username")
	home := flags.String("home", "", "linux home directory")
	stateDir := flags.String("state-dir", "", "private worker state directory")
	cacheSocket := flags.String("thumbnail-cache-socket", "", "broker thumbnail cache socket")
	cacheToken := flags.String("thumbnail-cache-token", "", "broker thumbnail cache capability")
	elevationExpiry := flags.String("elevation-expires-at", "", "launcher-assigned deadline for elevated access")
	taskSocket := flags.String("elevation-task-socket", "", "private elevated task socket")
	recoverCompression := flags.Bool("recover-compression", false, "clean an exited elevated worker's compression staging")
	_ = flags.Parse(args)

	if *username == "" || *home == "" || (!*recoverCompression && (*socketPath == "" || *cacheSocket == "" || *cacheToken == "")) {
		fatalIf(errors.New("worker requires socket, identity and thumbnail cache capability arguments"), "worker configuration failed")
	}
	var expiresAt time.Time
	if *elevationExpiry != "" {
		var err error
		expiresAt, err = time.Parse(time.RFC3339Nano, *elevationExpiry)
		fatalIf(err, "invalid elevated worker deadline")
		now := time.Now()
		expiresAt = now.Add(expiresAt.Sub(now))
	}
	cfg, err := config.Load(*configPath)
	fatalIf(err, "worker configuration failed")
	fatalIf(validateBuildConfig(cfg), "worker configuration is incompatible with this "+buildMode+" build")
	if *recoverCompression || !expiresAt.IsZero() {
		if os.Geteuid() != 0 || *stateDir == "" {
			fatalIf(errors.New("elevated worker requires a private state directory"), "worker configuration failed")
		}
		lock, err := launcher.LockElevatedState(*stateDir)
		fatalIf(err, "lock elevated worker state")
		defer lock.Close()
	}
	rootCfg, err := cfg.RootsForUser(*username, *home)
	fatalIf(err, "resolve worker roots")
	roots := make([]filesystem.Root, 0, len(rootCfg))
	for _, r := range rootCfg {
		roots = append(roots, filesystem.Root{Name: r.Name, Path: r.Path, ExcludedNames: r.ExcludedNames, ExcludedPaths: r.ExcludedPaths})
	}
	resolver, err := filesystem.NewResolver(roots)
	fatalIf(err, "filesystem resolver failed")
	if *recoverCompression {
		extractor := archive.New(archive.Config{}, resolver)
		fatalIf(operations.RecoverStoredCompressionStages(filepath.Join(*stateDir, "tasks.db"), extractor.RecoverCompressionReceipt), "recover compression staging")
		return
	}
	folderSizes, err := cfg.FolderSizes.Policy()
	fatalIf(err, "folder-size cache configuration failed")
	workerStateDir := *stateDir
	if workerStateDir == "" {
		workerStateDir = filepath.Join(*home, ".local", "share", "webfile")
	}
	folderCache := foldersizecache.New(folderSizes)
	// Elevated workers use an isolated, temporary state directory.
	if cfg.FolderSizes.Backend == "sqlite" && (os.Geteuid() != 0 || *stateDir == "") {
		openCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		persistent, err := foldersizecache.OpenSQLite(openCtx, filepath.Join(workerStateDir, "folder-sizes.db"), folderSizes)
		cancel()
		if err != nil {
			slog.Warn("folder-size SQLite cache unavailable; using memory", "err", err)
		} else {
			folderCache = persistent
		}
	}
	files := filesystem.NewServiceWithOptions(resolver, cfg.EditorMaxBytes, filesystem.ThumbnailOptions{
		Cache:                thumbnailcache.NewClient(*cacheSocket, *cacheToken),
		ImagesDisabled:       cfg.Thumbnails.ImageWorkers == 0,
		VideosDisabled:       cfg.Thumbnails.VideoWorkers == 0,
		ImageWorkers:         cfg.Thumbnails.ImageWorkers,
		VideoWorkers:         cfg.Thumbnails.VideoWorkers,
		VideoFFmpegThreads:   cfg.Thumbnails.VideoFFmpegThreads,
		VideoTimeout:         time.Duration(cfg.Thumbnails.VideoTimeoutSeconds) * time.Second,
		MaxQueued:            cfg.Thumbnails.MaxQueued,
		ScanEntriesPerSecond: cfg.Thumbnails.ScanEntriesPerSecond,
		ScanInterval:         cfg.Thumbnails.SweepInterval(),
	}, folderCache)
	defer files.Close()
	uploadDir := filepath.Join(workerStateDir, "uploads")
	var uploads *filesystem.UploadManager
	if expiresAt.IsZero() {
		uploads = filesystem.NewUploadManager(resolver, uploadDir)
	} else {
		uploads = filesystem.NewElevatedUploadManager(resolver, uploadDir)
	}
	uploadCleanupCtx, stopUploadCleanup := context.WithCancel(context.Background())
	defer stopUploadCleanup()
	pollInterval, err := time.ParseDuration(cfg.Watch.PollInterval)
	fatalIf(err, "invalid watch.poll_interval")
	watchManager, err := watch.New(watch.Options{Polling: watch.PollingMode(cfg.Watch.Polling), PollInterval: pollInterval})
	fatalIf(err, "filesystem watcher failed")
	defer watchManager.Close()
	extractor := archive.New(archive.Config{
		Executable:         cfg.Archive.Executable,
		CreateArgs:         cfg.Archive.CreateArgs,
		ExtractArgs:        cfg.Archive.ExtractArgs,
		InspectArgs:        cfg.Archive.InspectArgs,
		InspectPasswordArg: cfg.Archive.InspectPasswordArg,
	}, resolver)
	taskDatabase := filepath.Join(workerStateDir, "tasks.db")
	opManager, err := operations.Open(taskDatabase, 100, 2)
	fatalIf(err, "open task database")
	opManager.SetElevationDeadline(expiresAt)
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()
		if err := opManager.Close(closeCtx); err != nil {
			slog.Error("close task manager", slog.String("err", err.Error()))
		}
	}()
	app := httpserver.NewWorker(files, uploads, watchManager, extractor, opManager, filepath.Join(workerStateDir, "downloads"))
	go uploads.RunCleanup(uploadCleanupCtx)

	_ = os.Remove(*socketPath)
	listener, err := net.Listen("unix", *socketPath)
	fatalIf(err, "worker listen failed")
	defer listener.Close()
	_ = os.Chmod(*socketPath, 0o600)

	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, stop := context.WithCancel(signals)
	defer stop()
	if *taskSocket != "" {
		fatalIf(validateElevationTaskSocket(*socketPath, *taskSocket, expiresAt), "invalid elevated task socket")
		taskListener, err := net.Listen("unix", *taskSocket)
		fatalIf(err, "elevated task listener failed")
		defer taskListener.Close()
		_ = os.Chmod(*taskSocket, 0o600)
		taskServer := &http.Server{Handler: app.ElevationTaskHandler(stop), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
		defer taskServer.Close()
		go func() {
			if err := taskServer.Serve(taskListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("elevated task listener stopped", "err", err)
			}
		}()
	}
	slog.Info("filesystem worker ready", slog.String("user", *username), slog.Int("uid", os.Geteuid()))
	stopBackground := func() {
		stopUploadCleanup()
		files.StopBackgroundWork()
	}
	fatalIf(serveFilesystemWorker(ctx, expiresAt, listener, app.HandlerForLifetime, opManager, stopBackground), "worker stopped")
}

func validateElevationTaskSocket(workerSocket, taskSocket string, expiresAt time.Time) error {
	if expiresAt.IsZero() || taskSocket != filepath.Join(filepath.Dir(workerSocket), "tasks.sock") || taskSocket == workerSocket {
		return errors.New("task socket must be beside the elevated filesystem socket")
	}
	return nil
}

func serveFilesystemWorker(ctx context.Context, expiresAt time.Time, listener net.Listener, makeHandler func(context.Context) http.Handler, tasks *operations.Manager, stopBackground func()) error {
	access := context.Background()
	if !expiresAt.IsZero() {
		deadlineCtx, cancel := context.WithDeadline(ctx, expiresAt)
		defer cancel()
		access = deadlineCtx
	}
	handler := makeHandler(access)
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !expiresAt.IsZero() && !time.Now().Before(expiresAt) {
				http.Error(w, "Elevated access expired", http.StatusForbidden)
				return
			}
			handler.ServeHTTP(w, r)
		}),
		BaseContext:       func(net.Listener) context.Context { return access },
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	serving := make(chan error, 1)
	go func() { serving <- server.Serve(listener) }()
	select {
	case err := <-serving:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	case <-access.Done():
	}

	if expiresAt.IsZero() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	} else {
		// Shut down the request surface before waiting for detached transfers.
		_ = server.Close()
	}
	<-serving
	if errors.Is(access.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		slog.Info("filesystem elevation expired; finishing running transfers")
		backgroundStopped := make(chan struct{})
		go func() {
			defer close(backgroundStopped)
			stopBackground()
		}()
		// SIGTERM (manual revocation or launcher shutdown) interrupts this wait.
		_ = tasks.DrainElevatedTransfers(ctx)
		select {
		case <-backgroundStopped:
		case <-ctx.Done():
		}
	}
	return nil
}

func fatalIf(err error, message string) {
	if err == nil {
		return
	}
	slog.Error(message, slog.String("err", err.Error()))
	os.Exit(1)
}
