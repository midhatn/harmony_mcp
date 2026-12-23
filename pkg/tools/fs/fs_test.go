// SPDX-License-Identifier: MIT

package fs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func setupFSTestSession(t *testing.T, allowed, denied []string) *mcp.ClientSession {
	t.Helper()
	cfg := config.DefaultConfig().Policy
	cfg.AuditLogPath = ""
	cfg.AllowedPaths = allowed
	cfg.DeniedPaths = denied
	pol, err := policy.New(cfg)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	t.Cleanup(func() { _ = pol.Close() })

	srv := mcp.NewServer(&mcp.Implementation{Name: "fs-test", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:    pol,
		Platform:  platform.New(),
		Transport: "http",
		Registry:  tools.NewRegistry(),
		Tracker:   tools.NewExecutionTracker(),
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "fs-client", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestNestedDeniedPathsBlockedInListSearchCopyDeleteMove(t *testing.T) {
	root := t.TempDir()
	sshDir := filepath.Join(root, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatalf("mkdir .ssh: %v", err)
	}
	secretPath := filepath.Join(sshDir, "id_rsa")
	if err := os.WriteFile(secretPath, []byte("-----BEGIN PRIVATE KEY-----\nTOPSECRET\n"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	okFile := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(okFile, []byte("hello world\n"+strings.Repeat("مرحبا_العالم_", 30)+"\n"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}

	sess := setupFSTestSession(t, []string{root}, []string{sshDir})
	ctx := context.Background()

	// 1. fs_list with include_hidden=true & depth=2 must NOT expose .ssh or id_rsa.
	listRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_list",
		Arguments: map[string]any{"path": root, "depth": 2, "include_hidden": true},
	})
	if err != nil || listRes.IsError {
		t.Fatalf("fs_list failed: err=%v res=%+v", err, listRes)
	}
	listJSON, _ := json.Marshal(listRes.StructuredContent)
	if strings.Contains(string(listJSON), "id_rsa") || strings.Contains(string(listJSON), ".ssh") {
		t.Fatalf("fs_list leaked denied subdirectory: %s", string(listJSON))
	}
	if !strings.Contains(string(listJSON), "notes.txt") {
		t.Fatalf("fs_list missed allowed sibling file: %s", string(listJSON))
	}

	// 2. fs_search must NOT read/return matches from denied .ssh directory.
	searchRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_search",
		Arguments: map[string]any{"root": root, "content_regex": "PRIVATE KEY|TOPSECRET"},
	})
	if err != nil || searchRes.IsError {
		t.Fatalf("fs_search failed: err=%v res=%+v", err, searchRes)
	}
	searchJSON, _ := json.Marshal(searchRes.StructuredContent)
	if strings.Contains(string(searchJSON), "PRIVATE KEY") || strings.Contains(string(searchJSON), "id_rsa") {
		t.Fatalf("fs_search exfiltrated denied file: %s", string(searchJSON))
	}

	// 3. fs_search UTF-8 snippet truncation on long Arabic line must stay valid UTF-8.
	utfRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_search",
		Arguments: map[string]any{"root": root, "content_regex": "مرحبا"},
	})
	if err != nil || utfRes.IsError {
		t.Fatalf("fs_search Arabic failed: err=%v res=%+v", err, utfRes)
	}
	var utfOut fsSearchOutput
	bUTF, _ := json.Marshal(utfRes.StructuredContent)
	_ = json.Unmarshal(bUTF, &utfOut)
	if len(utfOut.Matches) != 1 || !utf8.ValidString(utfOut.Matches[0].Snippet) {
		t.Fatalf("expected valid UTF-8 truncated snippet, got %+v", utfOut)
	}

	// 4. fs_manage(copy) must refuse copying a directory containing a denied subdirectory.
	backupDir := filepath.Join(root, "backup")
	cpRes, cpErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_manage",
		Arguments: map[string]any{"action": "copy", "path": root, "dest_path": backupDir, "recursive": true},
	})
	if cpErr == nil && (cpRes == nil || !cpRes.IsError) {
		t.Fatalf("expected copy of tree containing denied subdir to fail")
	}
	if _, statErr := os.Stat(filepath.Join(backupDir, ".ssh", "id_rsa")); statErr == nil {
		t.Fatalf("denied file was copied into backup directory")
	}

	// 5. fs_manage(delete, recursive=true) must refuse deleting a parent containing denied .ssh.
	delRes, delErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_manage",
		Arguments: map[string]any{"action": "delete", "path": root, "recursive": true, "use_recycle_bin": false},
	})
	if delErr == nil && (delRes == nil || !delRes.IsError) {
		t.Fatalf("expected recursive delete containing denied subdir to fail")
	}
	if _, statErr := os.Stat(secretPath); statErr != nil {
		t.Fatalf("denied secret file was deleted: %v", statErr)
	}
}

func TestFSManageCopySelfNoTruncateAndNoInfiniteRecursion(t *testing.T) {
	root := t.TempDir()
	srcFile := filepath.Join(root, "important.txt")
	if err := os.WriteFile(srcFile, []byte("precious-data-12345"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	subDir := filepath.Join(root, "tree")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir tree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}

	sess := setupFSTestSession(t, []string{root}, nil)
	ctx := context.Background()

	// 1. Self-copy src == dst must fail AND preserve original file contents (no 0-byte wipe!).
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_manage",
		Arguments: map[string]any{"action": "copy", "path": srcFile, "dest_path": srcFile},
	})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected self-copy to fail")
	}
	got, err := os.ReadFile(srcFile)
	if err != nil || string(got) != "precious-data-12345" {
		t.Fatalf("self-copy corrupted/wiped source file: err=%v content=%q", err, string(got))
	}

	// 2. Copying directory into itself (dst inside src) must fail immediately without recursion.
	recRes, recErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_manage",
		Arguments: map[string]any{"action": "copy", "path": subDir, "dest_path": filepath.Join(subDir, "nested"), "recursive": true},
	})
	if recErr == nil && (recRes == nil || !recRes.IsError) {
		t.Fatalf("expected copy of dir into itself to fail")
	}

	// 3. Delete with recursive=false on non-empty directory must fail even with default use_recycle_bin.
	delRes, delErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_manage",
		Arguments: map[string]any{"action": "delete", "path": subDir, "recursive": false},
	})
	if delErr == nil && (delRes == nil || !delRes.IsError) {
		t.Fatalf("expected non-recursive delete of non-empty directory to fail")
	}
	if _, statErr := os.Stat(filepath.Join(subDir, "a.txt")); statErr != nil {
		t.Fatalf("non-recursive delete removed files in non-empty directory: %v", statErr)
	}
}

func TestFSEditAndWritePreservePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX 0600 mode preservation verified on Unix/Linux/macOS")
	}
	root := t.TempDir()
	secretEnv := filepath.Join(root, ".env")
	if err := os.WriteFile(secretEnv, []byte("TOKEN=old\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	sess := setupFSTestSession(t, []string{root}, nil)
	ctx := context.Background()

	if res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_edit",
		Arguments: map[string]any{"path": secretEnv, "old_text": "old", "new_text": "new"},
	}); err != nil || res.IsError {
		t.Fatalf("fs_edit failed: err=%v res=%+v", err, res)
	}
	info, err := os.Stat(secretEnv)
	if err != nil {
		t.Fatalf("stat after fs_edit: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("fs_edit clobbered permissions: got %04o want 0600", info.Mode().Perm())
	}

	if res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_write",
		Arguments: map[string]any{"path": secretEnv, "content": "TOKEN=v2\n"},
	}); err != nil || res.IsError {
		t.Fatalf("fs_write failed: err=%v res=%+v", err, res)
	}
	info2, err := os.Stat(secretEnv)
	if err != nil {
		t.Fatalf("stat after fs_write: %v", err)
	}
	if info2.Mode().Perm() != 0o600 {
		t.Fatalf("fs_write clobbered permissions: got %04o want 0600", info2.Mode().Perm())
	}
}
