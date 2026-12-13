//go:build !unix

package pluginrun

import "os/exec"

func setupProcess(cmd *exec.Cmd) {}
