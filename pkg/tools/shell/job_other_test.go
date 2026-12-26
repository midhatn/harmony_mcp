//go:build !windows

// SPDX-License-Identifier: MIT

package shell

import "testing"

func TestUnixProcessGroupCloseDisarmsPostReapKill(t *testing.T) {
	pg := &processGroup{pgid: 999999}
	pg.Close()

	pg.mu.Lock()
	disarmed := pg.killed
	pg.mu.Unlock()
	if !disarmed {
		t.Fatalf("expected processGroup.Close() to disarm future Kill() calls on Unix")
	}

	// Subsequent Kill() must be a safe no-op even on a non-existent/reaped PGID.
	pg.Kill()
}
