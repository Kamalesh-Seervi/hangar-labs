//go:build !unix

package mcphub

import "os/exec"

func setProcessGroup(*exec.Cmd) {}

// killProcessGroup kills the command; process groups are Unix-only.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
