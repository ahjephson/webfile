package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"webfile/internal/foldersizecache"
	"webfile/internal/thumbnailsettings"
)

type Root struct {
	Name          string   `json:"name"`
	Path          string   `json:"path"`
	ExcludedNames []string `json:"excluded_names,omitempty"`
	ExcludedPaths []string `json:"excluded_paths,omitempty"`
}

type Archive struct {
	Executable         string   `json:"executable"`
	CreateArgs         []string `json:"create_args"`
	ExtractArgs        []string `json:"extract_args"`
	InspectArgs        []string `json:"inspect_args"`
	InspectPasswordArg string   `json:"inspect_password_arg"`
}

type TLS struct {
	CertificateFile string `json:"certificate_file"`
	PrivateKeyFile  string `json:"private_key_file"`
}

type Auth struct {
	Mode             string   `json:"mode"`
	PAMService       string   `json:"pam_service"`
	UserHeader       string   `json:"user_header"`
	TrustedProxies   []string `json:"trusted_proxies"`
	ProxySecretFile  string   `json:"proxy_secret_file"`
	LogoutURL        string   `json:"logout_url"`
	SessionTTL       string   `json:"session_ttl"`
	ElevationTTL     string   `json:"elevation_ttl"`
	ElevationGroups  []string `json:"elevation_groups"`
	CookieSecure     bool     `json:"cookie_secure"`
	LoginMaxAttempts int      `json:"login_max_attempts"`
	LoginWindow      string   `json:"login_window"`
	LoginBlock       string   `json:"login_block"`
}

type Runtime struct {
	WorkerDir      string `json:"worker_dir"`
	DataDir        string `json:"data_dir"`
	LauncherSocket string `json:"launcher_socket"`
	LauncherGroup  string `json:"launcher_group"`
	MinUserUID     uint32 `json:"min_user_uid"`
}

type Watch struct {
	Polling      string `json:"polling"`
	PollInterval string `json:"poll_interval"`
}

type Thumbnails struct {
	CacheDir             string `json:"cache_dir"`
	CacheSocket          string `json:"cache_socket"`
	CacheMaxBytes        int64  `json:"cache_max_bytes"`
	ImageWorkers         int    `json:"image_workers"`
	VideoWorkers         int    `json:"video_workers"`
	VideoFFmpegThreads   int    `json:"video_ffmpeg_threads"`
	VideoTimeoutSeconds  int    `json:"video_timeout_seconds"`
	MaxQueued            int    `json:"max_queued"`
	ScanEntriesPerSecond int    `json:"scan_entries_per_second"`
	ScanInterval         string `json:"scan_interval"`
}

func (t Thumbnails) SweepInterval() time.Duration {
	interval, _ := time.ParseDuration(t.ScanInterval)
	return interval
}

func (t Thumbnails) GenerationSettings() thumbnailsettings.Settings {
	return thumbnailsettings.Settings{
		ImagesEnabled: t.ImageWorkers != 0, VideosEnabled: t.VideoWorkers != 0,
		ImageWorkers: max(1, t.ImageWorkers), VideoWorkers: max(1, t.VideoWorkers),
		VideoFFmpegThreads: t.VideoFFmpegThreads, VideoTimeoutSeconds: t.VideoTimeoutSeconds, MaxQueued: t.MaxQueued,
	}
}

type Config struct {
	Listen         string                  `json:"listen"`
	EditorMaxBytes int64                   `json:"editor_max_bytes"`
	Roots          []Root                  `json:"roots"`
	Archive        Archive                 `json:"archive"`
	TLS            TLS                     `json:"tls"`
	Auth           Auth                    `json:"auth"`
	Runtime        Runtime                 `json:"runtime"`
	Watch          Watch                   `json:"watch"`
	Thumbnails     Thumbnails              `json:"thumbnails"`
	FolderSizes    foldersizecache.Options `json:"folder_sizes"`
}

func Default() Config {
	return Config{
		Listen:         "127.0.0.1:8080",
		EditorMaxBytes: 5 << 20,
		Archive: Archive{
			Executable:         "7zz",
			CreateArgs:         []string{"a", "-tzip", "-y", "-bsp1", "-bso0", "-bse2", "-snl", "{archive}"},
			ExtractArgs:        []string{"x", "-y", "-bsp1", "-bso0", "-bse2", "{archive}", "-o{destination}"},
			InspectArgs:        []string{"l", "-slt", "{archive}"},
			InspectPasswordArg: "-p",
		},
		Auth: Auth{
			Mode:             "none",
			PAMService:       "webfile",
			UserHeader:       "X-Authenticated-User",
			SessionTTL:       "12h",
			ElevationTTL:     "5m",
			LoginMaxAttempts: 5,
			LoginWindow:      "1m",
			LoginBlock:       "5m",
		},
		Runtime: Runtime{
			WorkerDir:      "/run/webfile/users",
			DataDir:        "/var/lib/webfile",
			LauncherSocket: "/run/webfile/launcher.sock",
			LauncherGroup:  "webfile",
			MinUserUID:     1000,
		},
		Watch:       Watch{Polling: "auto", PollInterval: "5s"},
		FolderSizes: foldersizecache.DefaultOptions(),
		Thumbnails: Thumbnails{
			CacheDir:             "/var/cache/webfile/thumbnails",
			CacheSocket:          "/run/webfile/cache/thumbnails.sock",
			CacheMaxBytes:        10 << 30,
			ImageWorkers:         2,
			VideoWorkers:         2,
			VideoFFmpegThreads:   2,
			VideoTimeoutSeconds:  300,
			MaxQueued:            200,
			ScanEntriesPerSecond: thumbnailsettings.DefaultScanRate,
			ScanInterval:         "24h",
		},
	}
}

func Load(path string) (Config, error) {
	cfg := Default()

	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	if strings.TrimSpace(c.Listen) == "" {
		return errors.New("listen is required")
	}
	if c.EditorMaxBytes <= 0 {
		return errors.New("editor_max_bytes must be greater than zero")
	}
	if _, err := c.FolderSizes.Policy(); err != nil {
		return err
	}
	if len(c.Roots) == 0 {
		return errors.New("at least one root is required")
	}

	seen := map[string]struct{}{}
	for i := range c.Roots {
		r := &c.Roots[i]
		r.Name = strings.TrimSpace(r.Name)
		if r.Name == "" || strings.ContainsAny(r.Name, `/\\`) {
			return fmt.Errorf("invalid root name %q", r.Name)
		}
		if _, ok := seen[strings.ToLower(r.Name)]; ok {
			return fmt.Errorf("duplicate root name %q", r.Name)
		}
		seen[strings.ToLower(r.Name)] = struct{}{}

		if strings.TrimSpace(r.Path) == "" {
			return fmt.Errorf("root %q has no path", r.Name)
		}
		if !strings.Contains(r.Path, "{home}") && !strings.Contains(r.Path, "{user}") {
			abs, err := filepath.Abs(r.Path)
			if err != nil {
				return fmt.Errorf("root %q: %w", r.Name, err)
			}
			r.Path = filepath.Clean(abs)
		}
		excluded := make(map[string]struct{}, len(r.ExcludedNames))
		for index, name := range r.ExcludedNames {
			if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) {
				return fmt.Errorf("root %q has invalid excluded name %q", r.Name, name)
			}
			if _, exists := excluded[name]; exists {
				return fmt.Errorf("root %q has duplicate excluded name %q", r.Name, name)
			}
			excluded[name] = struct{}{}
			r.ExcludedNames[index] = name
		}
		excludedPaths := make(map[string]struct{}, len(r.ExcludedPaths))
		for index, excludedPath := range r.ExcludedPaths {
			normalized, err := normalizeExcludedPath(excludedPath)
			if err != nil {
				return fmt.Errorf("root %q has invalid excluded path %q: %w", r.Name, excludedPath, err)
			}
			if _, exists := excludedPaths[normalized]; exists {
				return fmt.Errorf("root %q has duplicate excluded path %q", r.Name, excludedPath)
			}
			excludedPaths[normalized] = struct{}{}
			r.ExcludedPaths[index] = normalized
		}
	}

	if c.Archive.Executable != "" && len(c.Archive.CreateArgs) == 0 {
		return errors.New("archive.create_args is required when archive.executable is set")
	}
	if c.Archive.Executable != "" && len(c.Archive.ExtractArgs) == 0 {
		return errors.New("archive.extract_args is required when archive.executable is set")
	}
	if c.Archive.Executable != "" && len(c.Archive.InspectArgs) == 0 {
		return errors.New("archive.inspect_args is required when archive.executable is set")
	}
	if strings.Contains(c.Archive.InspectPasswordArg, "{password}") {
		return errors.New("archive.inspect_password_arg must be a non-secret password prefix and must not contain {password}")
	}
	if (strings.TrimSpace(c.TLS.CertificateFile) == "") != (strings.TrimSpace(c.TLS.PrivateKeyFile) == "") {
		return errors.New("tls.certificate_file and tls.private_key_file must be configured together")
	}
	if c.Auth.Mode != "none" && c.Auth.Mode != "pam" && c.Auth.Mode != "proxy" {
		return fmt.Errorf("unsupported auth.mode %q", c.Auth.Mode)
	}
	if c.Auth.PAMService == "" {
		c.Auth.PAMService = "webfile"
	}
	c.Auth.UserHeader = strings.TrimSpace(c.Auth.UserHeader)
	if c.Auth.UserHeader == "" {
		c.Auth.UserHeader = "X-Authenticated-User"
	}
	if !validHTTPHeaderName(c.Auth.UserHeader) {
		return fmt.Errorf("auth.user_header %q is not a valid HTTP header name", c.Auth.UserHeader)
	}
	for index, value := range c.Auth.TrustedProxies {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("auth.trusted_proxies contains invalid CIDR %q", value)
		}
		c.Auth.TrustedProxies[index] = prefix.Masked().String()
	}
	if c.Auth.Mode == "proxy" && len(c.Auth.TrustedProxies) == 0 {
		return errors.New("auth.trusted_proxies is required when auth.mode is proxy")
	}
	if c.Auth.Mode == "proxy" && strings.TrimSpace(c.Auth.ProxySecretFile) == "" {
		return errors.New("auth.proxy_secret_file is required when auth.mode is proxy")
	}
	if strings.EqualFold(c.Auth.UserHeader, "X-WebFile-Proxy-Token") {
		return errors.New("auth.user_header must differ from the proxy credential header")
	}
	for _, group := range c.Auth.ElevationGroups {
		if group == "" || strings.TrimSpace(group) != group || strings.ContainsAny(group, "/\\\x00\r\n:") {
			return errors.New("auth.elevation_groups contains an invalid group name")
		}
	}
	c.Auth.LogoutURL = strings.TrimSpace(c.Auth.LogoutURL)
	if c.Auth.LogoutURL != "" {
		logoutURL, err := url.Parse(c.Auth.LogoutURL)
		if err != nil || logoutURL.User != nil {
			return errors.New("auth.logout_url must be a same-origin path or an absolute HTTPS URL")
		}
		if logoutURL.IsAbs() {
			if !strings.EqualFold(logoutURL.Scheme, "https") || logoutURL.Host == "" {
				return errors.New("auth.logout_url must be a same-origin path or an absolute HTTPS URL")
			}
		} else if !strings.HasPrefix(c.Auth.LogoutURL, "/") || strings.HasPrefix(c.Auth.LogoutURL, "//") {
			return errors.New("auth.logout_url must be a same-origin path or an absolute HTTPS URL")
		}
	}
	if c.Auth.SessionTTL == "" {
		c.Auth.SessionTTL = "12h"
	}
	if c.Auth.ElevationTTL == "" {
		c.Auth.ElevationTTL = "5m"
	}
	if c.Auth.LoginMaxAttempts <= 0 {
		c.Auth.LoginMaxAttempts = 5
	}
	if c.Auth.LoginWindow == "" {
		c.Auth.LoginWindow = "1m"
	}
	if c.Auth.LoginBlock == "" {
		c.Auth.LoginBlock = "5m"
	}
	if c.Runtime.WorkerDir == "" {
		c.Runtime.WorkerDir = "/run/webfile/users"
	}
	if c.Runtime.DataDir == "" {
		c.Runtime.DataDir = "/var/lib/webfile"
	}
	if c.Runtime.LauncherSocket == "" {
		c.Runtime.LauncherSocket = "/run/webfile/launcher.sock"
	}
	if c.Runtime.LauncherGroup == "" {
		c.Runtime.LauncherGroup = "webfile"
	}
	if c.Runtime.MinUserUID == 0 {
		c.Runtime.MinUserUID = 1000
	}
	if c.Watch.Polling == "" {
		c.Watch.Polling = "auto"
	}
	if c.Watch.Polling != "auto" && c.Watch.Polling != "always" && c.Watch.Polling != "disabled" {
		return fmt.Errorf("unsupported watch.polling %q", c.Watch.Polling)
	}
	if c.Watch.PollInterval == "" {
		c.Watch.PollInterval = "5s"
	}
	if strings.TrimSpace(c.Thumbnails.CacheDir) == "" || !filepath.IsAbs(c.Thumbnails.CacheDir) {
		return errors.New("thumbnails.cache_dir must be an absolute path")
	}
	c.Thumbnails.CacheDir = filepath.Clean(c.Thumbnails.CacheDir)
	if strings.TrimSpace(c.Thumbnails.CacheSocket) == "" || !filepath.IsAbs(c.Thumbnails.CacheSocket) {
		return errors.New("thumbnails.cache_socket must be an absolute path")
	}
	c.Thumbnails.CacheSocket = filepath.Clean(c.Thumbnails.CacheSocket)
	if c.Thumbnails.CacheMaxBytes <= 0 {
		return errors.New("thumbnails.cache_max_bytes must be greater than zero")
	}
	if c.Thumbnails.ImageWorkers < 0 || c.Thumbnails.ImageWorkers > 32 || c.Thumbnails.VideoWorkers < 0 || c.Thumbnails.VideoWorkers > 32 || c.Thumbnails.VideoFFmpegThreads < 1 || c.Thumbnails.VideoFFmpegThreads > 32 {
		return errors.New("thumbnail worker counts must be between 0 and 32; video threads must be between 1 and 32")
	}
	if c.Thumbnails.VideoTimeoutSeconds <= 0 || c.Thumbnails.VideoTimeoutSeconds > 3600 {
		return errors.New("thumbnails.video_timeout_seconds must be between 1 and 3600")
	}
	if c.Thumbnails.MaxQueued <= 0 || c.Thumbnails.MaxQueued > 10000 {
		return errors.New("thumbnails.max_queued must be between 1 and 10000")
	}
	if c.Thumbnails.ScanEntriesPerSecond <= 0 || c.Thumbnails.ScanEntriesPerSecond > 10000 {
		return errors.New("thumbnails.scan_entries_per_second must be between 1 and 10000")
	}
	if c.Thumbnails.SweepInterval() < time.Second {
		return errors.New("thumbnails.scan_interval must be a duration of at least 1s")
	}
	return nil
}

func validHTTPHeaderName(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char >= 127 || char <= 32 || strings.ContainsRune(`()<>@,;:\"/[]?={} `, char) {
			return false
		}
	}
	return true
}

func normalizeExcludedPath(value string) (string, error) {
	if value == "" || strings.Contains(value, `\`) {
		return "", errors.New("must be a non-empty root-relative path using forward slashes")
	}
	for _, segment := range strings.Split(strings.TrimPrefix(value, "/"), "/") {
		if segment == "." || segment == ".." {
			return "", errors.New("must not contain . or .. path segments")
		}
	}
	normalized := path.Clean("/" + strings.TrimPrefix(value, "/"))
	if normalized == "/" {
		return "", errors.New("cannot exclude the root itself")
	}
	return normalized, nil
}

func (c Config) RootsForUser(username, home string) ([]Root, error) {
	out := make([]Root, 0, len(c.Roots))
	for _, root := range c.Roots {
		p := strings.ReplaceAll(root.Path, "{home}", home)
		p = strings.ReplaceAll(p, "{user}", username)
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("root %q does not resolve to an absolute path", root.Name)
		}
		root.Path = filepath.Clean(p)
		out = append(out, root)
	}
	return out, nil
}
