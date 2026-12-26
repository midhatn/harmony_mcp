// SPDX-License-Identifier: MIT

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListenAddrIPv4AndIPv6(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Port = 8765

	cases := []struct {
		host string
		want string
	}{
		{"127.0.0.1", "127.0.0.1:8765"},
		{"0.0.0.0", "0.0.0.0:8765"},
		{"::1", "[::1]:8765"},
		{"::", "[::]:8765"},
		{"fe80::1", "[fe80::1]:8765"},
	}
	for _, tc := range cases {
		cfg.Server.Host = tc.host
		if got := cfg.ListenAddr(); got != tc.want {
			t.Fatalf("ListenAddr(%q) = %q, want %q", tc.host, got, tc.want)
		}
	}
}

func TestHubEnabledFalseAndFalsyEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlContent := `
server:
  host: "127.0.0.1"
  port: 8765
  lan: true
  tls: true
  headless: true
hub:
  enabled: false
  servers:
    demo:
      command: "echo"
      args: ["hi"]
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	// Explicit hub.enabled: false must NOT be overwritten to true by applyDefaults.
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Hub.IsEnabled() {
		t.Fatalf("expected hub.enabled: false to be honored, got IsEnabled()=true")
	}

	// Falsy environment variables must override true values from config.yaml.
	t.Setenv("HARMONY_MCP_LAN", "0")
	t.Setenv("HARMONY_MCP_TLS", "false")
	t.Setenv("HARMONY_MCP_HEADLESS", "false")

	cfg2, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load with falsy env: %v", err)
	}
	if cfg2.Server.LAN || cfg2.Server.TLS || cfg2.Server.Headless {
		t.Fatalf("expected falsy env vars to override config true values: lan=%v tls=%v headless=%v",
			cfg2.Server.LAN, cfg2.Server.TLS, cfg2.Server.Headless)
	}

	// Omitted hub.enabled with servers still auto-enables Hub.
	autoPath := filepath.Join(dir, "auto.yaml")
	if err := os.WriteFile(autoPath, []byte("hub:\n  servers:\n    demo:\n      command: echo\n"), 0o600); err != nil {
		t.Fatalf("write auto config: %v", err)
	}
	cfg3, err := Load(autoPath)
	if err != nil {
		t.Fatalf("Load auto: %v", err)
	}
	if !cfg3.Hub.IsEnabled() {
		t.Fatalf("expected omitted hub.enabled with servers to default to enabled")
	}
}

func TestQuranDBEnvOverride(t *testing.T) {
	t.Setenv("HARMONY_QURAN_DB", "/opt/harmony/hqur_v1.q4qr")
	cfg, err := Load(filepath.Join(t.TempDir(), "nonexistent.yaml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Quran.DBPath != "/opt/harmony/hqur_v1.q4qr" {
		t.Fatalf("expected HARMONY_QURAN_DB override, got %q", cfg.Quran.DBPath)
	}
}

func TestProgressHeartbeatSecDefaultEnvAndValidation(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "nonexistent.yaml"))
	if err != nil {
		t.Fatalf("Load default: %v", err)
	}
	if cfg.Server.ProgressHeartbeatSec != 30 {
		t.Fatalf("expected default progress_heartbeat_sec=30, got %d", cfg.Server.ProgressHeartbeatSec)
	}

	t.Setenv("HARMONY_MCP_PROGRESS_HEARTBEAT_SEC", "15")
	cfg2, err := Load(filepath.Join(t.TempDir(), "nonexistent.yaml"))
	if err != nil {
		t.Fatalf("Load env override: %v", err)
	}
	if cfg2.Server.ProgressHeartbeatSec != 15 {
		t.Fatalf("expected HARMONY_MCP_PROGRESS_HEARTBEAT_SEC=15, got %d", cfg2.Server.ProgressHeartbeatSec)
	}

	cfg2.Server.ProgressHeartbeatSec = -1
	if err := cfg2.Validate(); err == nil {
		t.Fatalf("expected negative progress_heartbeat_sec to fail validation")
	}
}
