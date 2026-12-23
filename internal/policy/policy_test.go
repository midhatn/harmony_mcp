package policy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/midhatn/harmony_mcp/internal/config"
)

func TestPolicyProfilesAndKillSwitch(t *testing.T) {
	tmpDir := t.TempDir()
	auditPath := filepath.Join(tmpDir, "audit.jsonl")

	// Full profile allows everything until paused.
	cfg := config.DefaultConfig().Policy
	cfg.Profile = config.ProfileFull
	cfg.AuditLogPath = auditPath
	cfg.DeniedPaths = []string{filepath.Join(tmpDir, "secret")}

	eng, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer eng.Close()

	if err := eng.CheckTool("shell_exec", false); err != nil {
		t.Fatalf("expected shell_exec allowed in full profile, got %v", err)
	}
	if err := eng.CheckPath(filepath.Join(tmpDir, "secret", "keys.txt"), false); !errors.Is(err, ErrPathDenied) {
		t.Fatalf("expected ErrPathDenied for denied path, got %v", err)
	}

	// Engage kill-switch.
	eng.SetPaused(true)
	if err := eng.CheckTool("system_info", true); !errors.Is(err, ErrPaused) {
		t.Fatalf("expected ErrPaused, got %v", err)
	}
	eng.SetPaused(false)

	// Audit recording.
	eng.RecordAudit(AuditEvent{Tool: "fs_read", Transport: "http", OK: true, DurationMs: 4})
	recent := eng.RecentAudit(10)
	if len(recent) != 1 || recent[0].Tool != "fs_read" {
		t.Fatalf("unexpected recent audit: %+v", recent)
	}

	// Readonly profile blocks write/exec tools.
	roCfg := config.DefaultConfig().Policy
	roCfg.Profile = config.ProfileReadOnly
	roCfg.AuditLogPath = ""
	roEng, err := New(roCfg)
	if err != nil {
		t.Fatalf("New readonly: %v", err)
	}
	if err := roEng.CheckTool("fs_read", true); err != nil {
		t.Fatalf("expected fs_read allowed in readonly, got %v", err)
	}
	if err := roEng.CheckTool("shell_exec", false); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("expected ErrToolDenied for shell_exec in readonly, got %v", err)
	}
}

func TestCheckPathBlocksSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	allowedDir := filepath.Join(base, "allowed")
	deniedDir := filepath.Join(base, "secret")
	if err := os.MkdirAll(allowedDir, 0o755); err != nil {
		t.Fatalf("mkdir allowed: %v", err)
	}
	if err := os.MkdirAll(deniedDir, 0o755); err != nil {
		t.Fatalf("mkdir secret: %v", err)
	}
	secretFile := filepath.Join(deniedDir, "id_rsa")
	if err := os.WriteFile(secretFile, []byte("SECRET"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	linkFile := filepath.Join(allowedDir, "sneaky_file")
	if err := os.Symlink(secretFile, linkFile); err != nil {
		t.Skipf("symlink creation unavailable in this environment: %v", err)
	}
	linkDir := filepath.Join(allowedDir, "sneaky_dir")
	if err := os.Symlink(deniedDir, linkDir); err != nil {
		t.Skipf("dir symlink creation unavailable in this environment: %v", err)
	}

	cfg := config.DefaultConfig().Policy
	cfg.AuditLogPath = ""
	cfg.AllowedPaths = []string{allowedDir}
	cfg.DeniedPaths = []string{deniedDir}
	eng, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer eng.Close()

	// Normal path inside allowedDir passes.
	if err := eng.CheckPath(filepath.Join(allowedDir, "notes.txt"), true); err != nil {
		t.Fatalf("expected normal allowed path permitted, got %v", err)
	}
	// Symlink to denied file must be blocked.
	if err := eng.CheckPath(linkFile, false); !errors.Is(err, ErrPathDenied) {
		t.Fatalf("expected symlink to secretFile denied, got %v", err)
	}
	// Existing and not-yet-created files through symlinked directory must be blocked!
	if err := eng.CheckPath(filepath.Join(linkDir, "id_rsa"), false); !errors.Is(err, ErrPathDenied) {
		t.Fatalf("expected file inside symlinked denied dir blocked, got %v", err)
	}
	if err := eng.CheckPath(filepath.Join(linkDir, "new_file.txt"), true); !errors.Is(err, ErrPathDenied) {
		t.Fatalf("expected new write target inside symlinked denied dir blocked, got %v", err)
	}
}

func TestBalancedCommandDenylistAndEnvInjection(t *testing.T) {
	cfg := config.DefaultConfig().Policy
	cfg.Profile = config.ProfileBalanced
	cfg.AuditLogPath = ""
	eng, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer eng.Close()

	blockedCmds := []string{
		"diskpart",
		"dis`kpart",
		`"disk""part"`,
		"bcdedit /set",
		"rm -rf /",
		"rm -r -f /",
		"rm -rf /*",
		"rm -rf / --no-preserve-root",
		`Remove-Item C:\Windows -Recurse -Force`,
		`ri C:\Windows\System32`,
		`del C:\Windows\win.ini`,
		`powershell -EncodedCommand SQBFAFgA`,
		`pwsh -enc SQBFAFgA`,
		`dd if=/dev/zero of=/dev/sda`,
		`vssadmin delete shadows /all`,
	}
	for _, cmd := range blockedCmds {
		if err := eng.CheckCommand(cmd); !errors.Is(err, ErrCmdDenied) {
			t.Errorf("expected balanced profile to block %q, got %v", cmd, err)
		}
	}

	if err := eng.CheckCommand("echo hello world"); err != nil {
		t.Fatalf("expected benign command allowed, got %v", err)
	}

	// Dangerous environment variables must be rejected.
	for _, key := range []string{
		"LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES",
		"BASH_ENV", "ENV", "PROMPT_COMMAND", "PSModulePath",
		"ComSpec", "PATH", "PATHEXT", "IFS", "NODE_OPTIONS",
		"PYTHONSTARTUP", "PERL5OPT", "RUBYOPT", "BASH_FUNC_x%%",
	} {
		if err := eng.CheckEnv(map[string]string{key: "/tmp/evil.so"}); !errors.Is(err, ErrEnvDenied) {
			t.Errorf("expected CheckEnv to reject %q, got %v", key, err)
		}
	}
	if err := eng.CheckEnv(map[string]string{"APP_ENV": "staging"}); err != nil {
		t.Fatalf("expected benign env var allowed, got %v", err)
	}
}

func TestAuditRedactionAndUTF8SafeTruncation(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	cfg := config.DefaultConfig().Policy
	cfg.AuditLogPath = auditPath
	eng, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer eng.Close()

	eng.RecordAudit(AuditEvent{
		Tool:      "clipboard_set",
		Transport: "http",
		Args:      `{"text":"SuperSecretPassword123!"}`,
		OK:        true,
	})
	eng.RecordAudit(AuditEvent{
		Tool:      "shell_exec",
		Transport: "http",
		Args:      `{"command":"curl -H 'Authorization: Bearer tok_secret_abcdefgh12345' https://api.example","env":{"API_KEY":"sk-live1234567890abcdef"}}`,
		OK:        true,
	})
	eng.RecordAudit(AuditEvent{
		Tool:      "fs_read",
		Transport: "http",
		Args:      `{"path":"` + strings.Repeat("مرحبا_世界_", 100) + `"}`,
		OK:        true,
	})

	recent := eng.RecentAudit(10)
	if len(recent) != 3 {
		t.Fatalf("expected 3 audit events, got %d", len(recent))
	}
	if strings.Contains(recent[0].Args, "SuperSecretPassword123!") {
		t.Fatalf("clipboard_set text leaked in RecentAudit: %s", recent[0].Args)
	}
	if strings.Contains(recent[1].Args, "tok_secret_abcdefgh12345") || strings.Contains(recent[1].Args, "sk-live1234567890abcdef") {
		t.Fatalf("secrets leaked in RecentAudit: %s", recent[1].Args)
	}
	if !utf8.ValidString(recent[2].Args) {
		t.Fatalf("truncated Arabic/CJK audit args produced invalid UTF-8: %x", []byte(recent[2].Args))
	}

	rawLog, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit.jsonl: %v", err)
	}
	if strings.Contains(string(rawLog), "SuperSecretPassword123!") || strings.Contains(string(rawLog), "tok_secret_abcdefgh12345") {
		t.Fatalf("secrets leaked into audit.jsonl: %s", string(rawLog))
	}
}

func TestCheckResourceHonorsDisabledUnderlyingTool(t *testing.T) {
	cfg := config.DefaultConfig().Policy
	cfg.AuditLogPath = ""
	cfg.DisabledTools = []string{"clipboard_get"}
	eng, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer eng.Close()

	if err := eng.CheckResource("resource:harmony_clipboard", "clipboard_get", true); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("expected disabled underlying tool to block resource, got %v", err)
	}
	if err := eng.CheckResource("resource:harmony_system_info", "system_info", true); err != nil {
		t.Fatalf("expected enabled resource allowed, got %v", err)
	}
}
