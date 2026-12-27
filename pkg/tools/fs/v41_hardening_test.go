// SPDX-License-Identifier: MIT

package fs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func setupFSTestSessionWithBudget(t *testing.T, maxOutputBytes int, allowed, denied []string) *mcp.ClientSession {
	t.Helper()
	cfg := config.DefaultConfig().Policy
	cfg.AuditLogPath = ""
	cfg.MaxOutputBytes = maxOutputBytes
	cfg.AllowedPaths = allowed
	cfg.DeniedPaths = denied
	pol, err := policy.New(cfg)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	t.Cleanup(func() { _ = pol.Close() })

	srv := mcp.NewServer(&mcp.Implementation{Name: "fs-v41-test", Version: "1.0.0"}, nil)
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
	client := mcp.NewClient(&mcp.Implementation{Name: "fs-v41-client", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestFSReadContiguousTruncationHugeLinesAndArabicCSV(t *testing.T) {
	root := t.TempDir()
	sess := setupFSTestSessionWithBudget(t, 256, []string{root}, nil)
	ctx := context.Background()

	// 1. Huge middle line must NOT be skipped to include line 3 out-of-order.
	midHugePath := filepath.Join(root, "تقرير_المبيعات.csv")
	line1 := "المنطقة,المبيعات,الملاحظات"
	line2 := "الرياض,95000," + strings.Repeat("تقرير_مفصل_", 60)
	line3 := "جدة,42000,مكتمل"
	if err := os.WriteFile(midHugePath, []byte(line1+"\n"+line2+"\n"+line3+"\n"), 0o644); err != nil {
		t.Fatalf("write csv: %v", err)
	}

	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_read",
		Arguments: map[string]any{"path": midHugePath, "start_line": 1, "end_line": 10},
	})
	if err != nil || res.IsError {
		t.Fatalf("fs_read failed: err=%v res=%+v", err, res)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	var out fsReadOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal fsReadOutput: %v", err)
	}
	if !out.Truncated {
		t.Fatalf("expected truncated=true, got %+v", out)
	}
	if out.EndLine != 1 {
		t.Fatalf("expected contiguous EndLine=1 when line 2 exceeds budget, got EndLine=%d content=%q", out.EndLine, out.Content)
	}
	if strings.Contains(out.Content, "جدة") {
		t.Fatalf("fs_read skipped oversized line 2 and included line 3 out of order: %q", out.Content)
	}
	if !utf8.ValidString(out.Content) {
		t.Fatalf("fs_read produced invalid UTF-8: %q", out.Content)
	}

	// 2. Huge FIRST line (> 4 MiB minified single line, no newlines) must NOT fail with bufio.ErrTooLong
	// and must return a bounded valid-UTF-8 preview instead of empty output.
	hugeSingle := filepath.Join(root, "بيانات_ضخمة.txt")
	payload := strings.Repeat("السلام_عليكم_ورحمة_الله_", 250000) // > 9 MiB single line
	if err := os.WriteFile(hugeSingle, []byte(payload), 0o644); err != nil {
		t.Fatalf("write huge single line: %v", err)
	}

	res2, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_read",
		Arguments: map[string]any{"path": hugeSingle, "start_line": 1, "end_line": 5},
	})
	if err != nil || res2.IsError {
		t.Fatalf("fs_read on >4MiB single line failed: err=%v res=%+v", err, res2)
	}
	raw2, _ := json.Marshal(res2.StructuredContent)
	var out2 fsReadOutput
	if err := json.Unmarshal(raw2, &out2); err != nil {
		t.Fatalf("unmarshal out2: %v", err)
	}
	if !out2.Truncated || out2.EndLine != 1 || out2.TotalLines != 1 {
		t.Fatalf("unexpected metadata for >4MiB single line: %+v", out2)
	}
	if len(out2.Content) == 0 || len(out2.Content) > 256 {
		t.Fatalf("expected non-empty bounded content <= 256 bytes, got %d bytes: %q", len(out2.Content), out2.Content)
	}
	if !utf8.ValidString(out2.Content) {
		t.Fatalf("truncated Arabic single line split UTF-8 rune: %q", out2.Content)
	}
}

func TestFSArabicUTF8PathsQuranMarkAndBinarySkipInSearch(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	sess := setupFSTestSessionWithBudget(t, 32768, []string{root}, nil)
	ctx := context.Background()

	// Write Arabic RTL filename & Quranic U+06DD content via fs_write, edit via fs_edit, search via fs_search.
	arabicPath := filepath.Join(root, "مجلد_العربية", "سورة_الفاتحة.txt")
	ayah := "بِسْمِ ٱللَّهِ ٱلرَّحْمَـٰنِ ٱلرَّحِيمِ \u06dd١\nالسطر الثاني\n"
	wRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_write",
		Arguments: map[string]any{"path": arabicPath, "content": ayah},
	})
	if err != nil || wRes.IsError {
		t.Fatalf("fs_write arabic path failed: err=%v res=%+v", err, wRes)
	}

	// Put a binary file with NUL bytes containing the search needle — fs_search must skip it.
	binPath := filepath.Join(root, "sample.pdf")
	if err := os.WriteFile(binPath, []byte("%PDF-1.7\x00\x01\x02السطر الثاني\x00binary"), 0o644); err != nil {
		t.Fatalf("write binary pdf: %v", err)
	}

	sRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_search",
		Arguments: map[string]any{"root": root, "content_regex": "السطر الثاني"},
	})
	if err != nil || sRes.IsError {
		t.Fatalf("fs_search failed: err=%v res=%+v", err, sRes)
	}
	sRaw, _ := json.Marshal(sRes.StructuredContent)
	var sOut fsSearchOutput
	if err := json.Unmarshal(sRaw, &sOut); err != nil {
		t.Fatalf("unmarshal search output: %v", err)
	}
	if len(sOut.Matches) != 1 || sOut.Matches[0].Path != arabicPath {
		t.Fatalf("expected exactly 1 match in Arabic text file (binary PDF skipped), got %+v", sOut.Matches)
	}

	// Verify Quranic U+06DD preserved verbatim on fs_read.
	rRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_read",
		Arguments: map[string]any{"path": arabicPath},
	})
	if err != nil || rRes.IsError {
		t.Fatalf("fs_read arabic failed: err=%v res=%+v", err, rRes)
	}
	rRaw, _ := json.Marshal(rRes.StructuredContent)
	if !strings.Contains(string(rRaw), "\u06dd") {
		t.Fatalf("fs_read lost Quranic end-of-ayah sign U+06DD: %s", string(rRaw))
	}

	// Path traversal escape outside AllowedPaths must be rejected.
	escapePath := filepath.Join(root, "..", filepath.Base(outside), "escape.txt")
	eRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_write",
		Arguments: map[string]any{"path": escapePath, "content": "blocked"},
	})
	if err == nil && (eRes == nil || !eRes.IsError) {
		t.Fatalf("expected path traversal escape %q to be blocked", escapePath)
	}
}
