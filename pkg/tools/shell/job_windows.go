//go:build windows

package shell

import (
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processGroup struct {
	mu     sync.Mutex
	job    windows.Handle
	closed bool
}

func configureProcessGroup(_ *exec.Cmd) {}

// attachProcessGroup creates a Win32 Job Object with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
// and assigns the started child process so cancelling or closing kills the entire process tree.
func attachProcessGroup(cmd *exec.Cmd) *processGroup {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	procHandle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	assignErr := windows.AssignProcessToJobObject(job, procHandle)
	_ = windows.CloseHandle(procHandle)
	if assignErr != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	return &processGroup{job: job}
}

func (pg *processGroup) Kill() {
	if pg == nil {
		return
	}
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.closed || pg.job == 0 {
		return
	}
	_ = windows.TerminateJobObject(pg.job, 1)
	_ = windows.CloseHandle(pg.job)
	pg.job = 0
	pg.closed = true
}

func (pg *processGroup) Close() {
	if pg == nil {
		return
	}
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.closed || pg.job == 0 {
		return
	}
	_ = windows.CloseHandle(pg.job)
	pg.job = 0
	pg.closed = true
}
