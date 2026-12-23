//go:build linux

// SPDX-License-Identifier: MIT

package platform

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLinuxLaunchAppSurvivesRequestContextCancel(t *testing.T) {
	b := &linuxBackend{smoothMouse: true}
	marker := filepath.Join(t.TempDir(), "launched.txt")

	reqCtx, cancel := context.WithCancel(context.Background())
	// Spawn sh that sleeps 200ms then creates marker; cancel reqCtx IMMEDIATELY after LaunchApp returns!
	err := b.LaunchApp(reqCtx, "/bin/sh", `-c "sleep 0.2 && echo ok > '`+marker+`'"`, "")
	cancel()
	if err != nil {
		t.Fatalf("LaunchApp failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(marker); err == nil && len(b) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("spawned app did not survive request ctx cancellation (marker %s missing)", marker)
}
