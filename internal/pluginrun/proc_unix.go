//go:build unix

package pluginrun

import (
	"os/exec"
	"syscall"
)

// setupProcess puts the plugin in its own process group and makes a timeout stop the whole group, so a plugin
// that started helpers cannot leave them running.
func setupProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
