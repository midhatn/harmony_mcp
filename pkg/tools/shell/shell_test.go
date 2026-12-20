package shell

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func TestShellExecCancellationKillsProcessTreeQuickly(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	tracker := tools.NewExecutionTracker()
	srv := mcp.NewServer(&mcp.Implementation{Name: "shell-test", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:    pol,
		Transport: "http",
		Tracker:   tracker,
		Registry:  tools.NewRegistry(),
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "shell-client", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	// Spawn a long-sleeping nested command and cancel via tracker.CancelAll() after 350ms.
	cmdStr := "sleep 30"
	shName := "sh"
	if runtime.GOOS == "windows" {
		shName = "cmd"
		cmdStr = "cmd /c ping -n 30 127.0.0.1 >nul"
	}

	go func() {
		time.Sleep(350 * time.Millisecond)
		tracker.CancelAll()
	}()

	start := time.Now()
	res, callErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_exec",
		Arguments: map[string]any{"shell": shName, "command": cmdStr, "timeout_sec": 30},
	})
	elapsed := time.Since(start)
	if callErr == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected cancelled shell_exec to return error, got res=%+v", res)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("cancelled shell_exec took too long to terminate process tree: %v", elapsed)
	}
}
