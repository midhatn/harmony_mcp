package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	AppName = "harmony-mcp"

	ProfileFull     = "full"
	ProfileBalanced = "balanced"
	ProfileReadOnly = "readonly"
)

// Config holds all runtime configuration for harmony-mcp.
type Config struct {
	Server     ServerConfig               `yaml:"server"`
	Tunnel     TunnelConfig               `yaml:"tunnel"`
	Auth       AuthConfig                 `yaml:"auth"`
	Policy     PolicyConfig               `yaml:"policy"`
	UI         UIConfig                   `yaml:"ui"`
	Hub        HubConfig                  `yaml:"hub"`
	HubServers map[string]HubServerConfig `yaml:"hub_servers,omitempty"`
	Quran      QuranConfig                `yaml:"quran"`
}

// QuranConfig configures the optional local offline canonical Hafs Uthmani Quran corpus
// (Tanzil Uthmani CC BY 3.0 UTF-8/XML or Harmony HQUR v1 .q4qr binary pack).
type QuranConfig struct {
	DBPath string `yaml:"db_path"`
}

// UIConfig configures the visual screen-edge overlay, system tray, and smooth mouse animation.
type UIConfig struct {
	OverlayEnabled       *bool  `yaml:"overlay_enabled"`
	OverlayMode          string `yaml:"overlay_mode"` // "gui" (default) or "all"
	HideOverlayInCapture bool   `yaml:"hide_overlay_in_capture"`
	SmoothMouse          *bool  `yaml:"smooth_mouse"`
	TrayEnabled          *bool  `yaml:"tray_enabled"`
	BorderColor          string `yaml:"border_color"`
	BorderThickness      int    `yaml:"border_thickness"`
	IdleHideSec          int    `yaml:"idle_hide_sec"`
}

// TrayActive returns whether the Windows system tray icon is enabled (defaults false unless --tray or config).
func (u UIConfig) TrayActive() bool {
	if u.TrayEnabled == nil {
		return false
	}
	return *u.TrayEnabled
}

// OverlayActive returns whether the visual screen-edge overlay is enabled (defaults true).
func (u UIConfig) OverlayActive() bool {
	if u.OverlayEnabled == nil {
		return true
	}
	return *u.OverlayEnabled
}

// SmoothMouseActive returns whether smooth eased cursor movement is enabled (defaults true).
func (u UIConfig) SmoothMouseActive() bool {
	if u.SmoothMouse == nil {
		return true
	}
	return *u.SmoothMouse
}

// ServerConfig configures the local HTTP listener, LAN TLS/mDNS mode, and external base URL.
type ServerConfig struct {
	Host                 string `yaml:"host"`
	Port                 int    `yaml:"port"`
	PublicURL            string `yaml:"public_url"`
	LAN                  bool   `yaml:"lan"`
	TLS                  bool   `yaml:"tls"`
	TLSEphemeral         bool   `yaml:"tls_ephemeral,omitempty"`
	Handle               string `yaml:"handle"`
	Headless             bool   `yaml:"headless"`
	Stateful             bool   `yaml:"stateful"`
	ProgressHeartbeatSec int    `yaml:"progress_heartbeat_sec,omitempty"`
}

// TunnelConfig configures optional automatic HTTPS tunnel launching.
type TunnelConfig struct {
	Provider    string `yaml:"provider"`     // "none", "ngrok", "cloudflared", "tailscale", "tailscale-serve"
	NgrokDomain string `yaml:"ngrok_domain"` // optional custom/static ngrok domain
}

// AuthConfig configures the embedded OAuth 2.1 server.
type AuthConfig struct {
	Passphrase         string `yaml:"passphrase"`
	AccessTokenTTL     string `yaml:"access_token_ttl"`
	RefreshTokenTTL    string `yaml:"refresh_token_ttl"`
	AllowDCR           bool   `yaml:"allow_dcr"`
	StaticClientID     string `yaml:"static_client_id"`
	StaticClientSecret string `yaml:"static_client_secret"`
}

// PolicyConfig configures safety guardrails, limits, and auditing.
type PolicyConfig struct {
	Profile                string   `yaml:"profile"`
	RateLimitPerMin        int      `yaml:"rate_limit_per_min"`
	DefaultShellTimeoutSec int      `yaml:"default_shell_timeout_sec"`
	MaxOutputBytes         int      `yaml:"max_output_bytes"`
	DisabledTools          []string `yaml:"disabled_tools"`
	AllowedPaths           []string `yaml:"allowed_paths"`
	DeniedPaths            []string `yaml:"denied_paths"`
	AuditLogPath           string   `yaml:"audit_log_path"`
}

// HubToolFilter controls allow/block filtering of tools exposed by a proxied stdio MCP server.
type HubToolFilter struct {
	Mode string   `yaml:"mode" json:"mode,omitempty"` // "", "allow", "block"
	List []string `yaml:"list" json:"list,omitempty"`
}

// HubServerConfig configures one downstream local stdio MCP server managed by the embedded Hub.
type HubServerConfig struct {
	Transport   string            `yaml:"transport" json:"transport,omitempty"` // default "stdio"
	Command     string            `yaml:"command" json:"command"`
	Args        []string          `yaml:"args" json:"args,omitempty"`
	Env         map[string]string `yaml:"env" json:"env,omitempty"`
	Cwd         string            `yaml:"cwd" json:"cwd,omitempty"`
	Description string            `yaml:"description" json:"description,omitempty"`
	LazyStart   *bool             `yaml:"lazy_start" json:"lazy_start,omitempty"` // default true
	TimeoutSec  int               `yaml:"timeout_sec" json:"timeout_sec,omitempty"`
	ToolFilter  HubToolFilter     `yaml:"tool_filter" json:"tool_filter,omitempty"`
}

// Lazy reports whether the downstream stdio server should be spawned lazily on first use (default true).
func (h HubServerConfig) Lazy() bool {
	if h.LazyStart == nil {
		return true
	}
	return *h.LazyStart
}

// HubConfig configures the embedded universal stdio MCP Hub.
type HubConfig struct {
	Enabled         *bool                      `yaml:"enabled"`
	ConfigFiles     []string                   `yaml:"config_files"`
	IdleShutdownSec int                        `yaml:"idle_shutdown_sec"`
	Servers         map[string]HubServerConfig `yaml:"servers"`
}

// IsEnabled reports whether the embedded Hub is enabled.
// If hub.enabled is explicitly set in config, that value is honored (even when false);
// otherwise Hub auto-enables when servers or config_files are configured.
func (h HubConfig) IsEnabled() bool {
	if h.Enabled != nil {
		return *h.Enabled
	}
	return len(h.Servers) > 0 || len(h.ConfigFiles) > 0
}

// DataDir returns the default application data directory (e.g. %LOCALAPPDATA%\harmony-mcp).
func DataDir() (string, error) {
	if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
		return filepath.Join(localAppData, AppName), nil
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(cfgDir, AppName), nil
}

// DefaultConfigPath returns the default config.yaml path.
func DefaultConfigPath() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yaml"), nil
}

// DefaultHandle returns the default Harmony handle for the current OS / mode.
func DefaultHandle(headless bool) string {
	if headless {
		return "server"
	}
	switch runtime.GOOS {
	case "windows":
		return "pc"
	case "darwin":
		return "mac"
	default:
		return "server"
	}
}

// DefaultConfig returns sensible production defaults with full control enabled.
func DefaultConfig() *Config {
	t := true
	return &Config{
		Server: ServerConfig{
			Host:                 "127.0.0.1",
			Port:                 8765,
			Handle:               DefaultHandle(false),
			ProgressHeartbeatSec: 30,
		},
		Tunnel: TunnelConfig{
			Provider: "none",
		},
		Auth: AuthConfig{
			AccessTokenTTL:  "15m",
			RefreshTokenTTL: "720h",
			AllowDCR:        true,
		},
		Policy: PolicyConfig{
			Profile:                ProfileFull,
			RateLimitPerMin:        120,
			DefaultShellTimeoutSec: 60,
			MaxOutputBytes:         32768,
		},
		UI: UIConfig{
			OverlayEnabled:  &t,
			OverlayMode:     "gui",
			SmoothMouse:     &t,
			BorderColor:     "#1D6BF3",
			BorderThickness: 10,
			IdleHideSec:     7,
		},
		Hub: HubConfig{
			IdleShutdownSec: 300,
			Servers:         map[string]HubServerConfig{},
		},
	}
}

// Load reads configuration from path (if it exists), applies defaults and env overrides, and validates it.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()

	if path == "" {
		defaultPath, err := DefaultConfigPath()
		if err == nil {
			if _, statErr := os.Stat(defaultPath); statErr == nil {
				path = defaultPath
			}
		}
	}

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read config %q: %w", path, err)
			}
		} else {
			if err := yaml.Unmarshal(data, cfg); err != nil {
				return nil, fmt.Errorf("parse config %q: %w", path, err)
			}
		}
	}

	cfg.applyEnvOverrides()
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Save writes cfg as YAML to path, creating parent directories if needed.
func Save(path string, cfg *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write config %q: %w", path, err)
	}
	return nil
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func parseBoolEnv(v string) (bool, bool) {
	b, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(v)))
	if err != nil {
		return false, false
	}
	return b, true
}

func (c *Config) applyEnvOverrides() {
	if v := firstEnv("HARMONY_MCP_HOST", "GEMINI_PC_MCP_HOST"); v != "" {
		c.Server.Host = v
	}
	if v := firstEnv("HARMONY_MCP_PORT", "GEMINI_PC_MCP_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil {
			c.Server.Port = p
		}
	}
	if v := firstEnv("HARMONY_MCP_PUBLIC_URL", "GEMINI_PC_MCP_PUBLIC_URL"); v != "" {
		c.Server.PublicURL = v
	}
	if v := firstEnv("HARMONY_MCP_HANDLE"); v != "" {
		c.Server.Handle = v
	}
	if v := firstEnv("HARMONY_MCP_LAN"); v != "" {
		if b, ok := parseBoolEnv(v); ok {
			c.Server.LAN = b
		}
	}
	if v := firstEnv("HARMONY_MCP_TLS"); v != "" {
		if b, ok := parseBoolEnv(v); ok {
			c.Server.TLS = b
		}
	}
	if v := firstEnv("HARMONY_MCP_HEADLESS"); v != "" {
		if b, ok := parseBoolEnv(v); ok {
			c.Server.Headless = b
		}
	}
	if v := firstEnv("HARMONY_MCP_PROGRESS_HEARTBEAT_SEC"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil {
			c.Server.ProgressHeartbeatSec = sec
		}
	}
	if v := firstEnv("HARMONY_MCP_TUNNEL", "GEMINI_PC_MCP_TUNNEL"); v != "" {
		c.Tunnel.Provider = v
	}
	if v := firstEnv("HARMONY_MCP_PASSPHRASE", "GEMINI_PC_MCP_PASSPHRASE"); v != "" {
		c.Auth.Passphrase = v
	}
	if v := firstEnv("HARMONY_MCP_PROFILE", "GEMINI_PC_MCP_PROFILE"); v != "" {
		c.Policy.Profile = v
	}
	if v := firstEnv("HARMONY_QURAN_DB", "HARMONY_MCP_QURAN_DB"); v != "" {
		c.Quran.DBPath = v
	}
}

func (c *Config) applyDefaults() {
	if c.Server.Host == "" {
		c.Server.Host = "127.0.0.1"
	}
	if c.Server.Port == 0 {
		c.Server.Port = 8765
	}
	if c.Server.ProgressHeartbeatSec == 0 {
		c.Server.ProgressHeartbeatSec = 30
	}
	c.Server.PublicURL = strings.TrimRight(strings.TrimSpace(c.Server.PublicURL), "/")
	c.Server.Handle = strings.TrimPrefix(strings.TrimSpace(c.Server.Handle), "@")
	if c.Server.Handle == "" {
		c.Server.Handle = DefaultHandle(c.Server.Headless)
	}
	if c.Tunnel.Provider == "" {
		c.Tunnel.Provider = "none"
	}
	c.Tunnel.Provider = strings.ToLower(strings.TrimSpace(c.Tunnel.Provider))
	if c.Auth.AccessTokenTTL == "" {
		c.Auth.AccessTokenTTL = "15m"
	}
	if c.Auth.RefreshTokenTTL == "" {
		c.Auth.RefreshTokenTTL = "720h"
	}
	if c.Policy.Profile == "" {
		c.Policy.Profile = ProfileFull
	}
	c.Policy.Profile = strings.ToLower(strings.TrimSpace(c.Policy.Profile))
	if c.Policy.DefaultShellTimeoutSec <= 0 {
		c.Policy.DefaultShellTimeoutSec = 60
	}
	if c.Policy.MaxOutputBytes <= 0 {
		c.Policy.MaxOutputBytes = 32768
	}
	if c.Policy.AuditLogPath == "" {
		if dir, err := DataDir(); err == nil {
			c.Policy.AuditLogPath = filepath.Join(dir, "audit.jsonl")
		}
	}
	if c.UI.OverlayMode == "" {
		c.UI.OverlayMode = "gui"
	}
	c.UI.OverlayMode = strings.ToLower(strings.TrimSpace(c.UI.OverlayMode))
	if c.UI.BorderColor == "" {
		c.UI.BorderColor = "#1D6BF3"
	}
	if c.UI.BorderThickness <= 0 {
		c.UI.BorderThickness = 10
	}
	if c.UI.IdleHideSec <= 0 {
		c.UI.IdleHideSec = 7
	}
	if c.Hub.Servers == nil {
		c.Hub.Servers = map[string]HubServerConfig{}
	}
	for name, srv := range c.HubServers {
		if _, exists := c.Hub.Servers[name]; !exists {
			c.Hub.Servers[name] = srv
		}
	}
	if c.Hub.IdleShutdownSec == 0 {
		c.Hub.IdleShutdownSec = 300
	}
	if c.Hub.Enabled == nil && (len(c.Hub.Servers) > 0 || len(c.Hub.ConfigFiles) > 0) {
		t := true
		c.Hub.Enabled = &t
	}
}

// Validate checks configuration values for safety and correctness.
func (c *Config) Validate() error {
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid server.port %d: must be 1-65535", c.Server.Port)
	}
	if c.Server.ProgressHeartbeatSec < 0 {
		return fmt.Errorf("invalid server.progress_heartbeat_sec %d: must be >= 0", c.Server.ProgressHeartbeatSec)
	}
	switch c.Tunnel.Provider {
	case "none", "ngrok", "cloudflared", "tailscale", "tailscale-serve":
	default:
		return fmt.Errorf("invalid tunnel.provider %q: must be none, ngrok, cloudflared, tailscale, or tailscale-serve", c.Tunnel.Provider)
	}
	switch c.Policy.Profile {
	case ProfileFull, ProfileBalanced, ProfileReadOnly:
	default:
		return fmt.Errorf("invalid policy.profile %q: must be full, balanced, or readonly", c.Policy.Profile)
	}
	if _, err := c.AccessTokenDuration(); err != nil {
		return fmt.Errorf("invalid auth.access_token_ttl: %w", err)
	}
	if _, err := c.RefreshTokenDuration(); err != nil {
		return fmt.Errorf("invalid auth.refresh_token_ttl: %w", err)
	}
	if c.Policy.RateLimitPerMin < 0 {
		return fmt.Errorf("invalid policy.rate_limit_per_min %d: must be >= 0", c.Policy.RateLimitPerMin)
	}
	switch c.UI.OverlayMode {
	case "gui", "all":
	default:
		return fmt.Errorf("invalid ui.overlay_mode %q: must be gui or all", c.UI.OverlayMode)
	}
	for name, srv := range c.Hub.Servers {
		if strings.TrimSpace(name) == "" {
			return errors.New("hub server name cannot be empty")
		}
		if strings.TrimSpace(srv.Command) == "" {
			return fmt.Errorf("hub server %q requires a command", name)
		}
		switch strings.ToLower(strings.TrimSpace(srv.ToolFilter.Mode)) {
		case "", "allow", "block":
		default:
			return fmt.Errorf("hub server %q has invalid tool_filter.mode %q: must be allow or block", name, srv.ToolFilter.Mode)
		}
	}
	return nil
}

// AccessTokenDuration parses auth.access_token_ttl.
func (c *Config) AccessTokenDuration() (time.Duration, error) {
	d, err := time.ParseDuration(c.Auth.AccessTokenTTL)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("must be a positive duration (got %q)", c.Auth.AccessTokenTTL)
	}
	return d, nil
}

// RefreshTokenDuration parses auth.refresh_token_ttl.
func (c *Config) RefreshTokenDuration() (time.Duration, error) {
	d, err := time.ParseDuration(c.Auth.RefreshTokenTTL)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("must be a positive duration (got %q)", c.Auth.RefreshTokenTTL)
	}
	return d, nil
}

// ListenAddr returns IPv4/IPv6-safe host:port (e.g. "127.0.0.1:8765" or "[::1]:8765").
func (c *Config) ListenAddr() string {
	return net.JoinHostPort(c.Server.Host, strconv.Itoa(c.Server.Port))
}
