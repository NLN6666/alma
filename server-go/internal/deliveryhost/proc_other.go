//go:build !windows

package deliveryhost

import (
	"os/exec"
	"syscall"
)

func configureChildProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

type childJob struct {
	pid int
}

func containChild(pid int) *childJob {
	return &childJob{pid: pid}
}

func (j *childJob) Terminate() {
	if j == nil || j.pid <= 0 {
		return
	}
	_ = syscall.Kill(-j.pid, syscall.SIGKILL)
}

func (j *childJob) Close() {}
