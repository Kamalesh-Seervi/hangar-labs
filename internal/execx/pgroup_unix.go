//go:build unix

package execx

import (
	"os/exec"
	"syscall"
)

// isolate starts c in its own process group, out of reach of the signals a
// terminal sends to its foreground group.
func isolate(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
