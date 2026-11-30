//go:build unix

package agentcli

import (
	"os/exec"
	"syscall"
)

// detach runs a check in a process group of its own, which its end kills whole: a CLI's helpers end with it.
func detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { kill(c); return nil }
}

func kill(c *exec.Cmd) {
	if c.Process != nil {
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
}
