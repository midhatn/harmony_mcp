// SPDX-License-Identifier: MIT

package tunnel

import (
	"os/exec"
	"runtime"
	"testing"
	"time"
)

func TestNgrokAddrMatchesPreventsTunnelHijack(t *testing.T) {
	if !ngrokAddrMatches("http://127.0.0.1:8765", "127.0.0.1:8765") {
		t.Fatalf("expected exact localhost match")
	}
	if !ngrokAddrMatches("http://localhost:8765", "127.0.0.1:8765") {
		t.Fatalf("expected localhost == 127.0.0.1 on same port")
	}
	if ngrokAddrMatches("http://127.0.0.1:3000", "127.0.0.1:8765") {
		t.Fatalf("expected unrelated port 3000 rejected")
	}
	if ngrokAddrMatches("http://192.168.1.50:8765", "127.0.0.1:8765") {
		t.Fatalf("expected non-loopback target rejected")
	}
	if ngrokAddrMatches("", "127.0.0.1:8765") {
		t.Fatalf("expected empty config.addr rejected")
	}
}

func TestWatchCmdExitFailsFast(t *testing.T) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd.exe", "/c", "exit 1")
	} else {
		cmd = exec.Command("sh", "-c", "exit 1")
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	done := watchCmdExit(cmd)
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("expected non-zero exit error")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("watchCmdExit did not report immediate child exit promptly")
	}
}
