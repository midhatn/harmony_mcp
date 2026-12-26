//go:build !windows

package shell

import (
	"os/exec"
	"sync"
	"syscall"
)

type processGroup struct {
	mu     sync.Mutex
	pgid   int
	killed bool
}

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func attachProcessGroup(cmd *exec.Cmd) *processGroup {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return &processGroup{pgid: cmd.Process.Pid}
}

func (pg *processGroup) Kill() {
	if pg == nil {
		return
	}
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.killed || pg.pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pg.pgid, syscall.SIGKILL)
	pg.killed = true
}

func (pg *processGroup) Close() {
	if pg == nil {
		return
	}
	pg.mu.Lock()
	pg.killed = true
	pg.mu.Unlock()
}
