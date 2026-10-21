//go:build unix

package execx

import (
	"os"
	"syscall"
)

// signalGroup signals a process and everything in its process group (Stream
// starts commands in their own group), so children that outlive the
// command do not keep running.
func signalGroup(p *os.Process, sig os.Signal) error {
	if p == nil {
		return nil
	}
	if s, ok := sig.(syscall.Signal); ok {
		if err := syscall.Kill(-p.Pid, s); err == nil {
			return nil
		}
	}
	return p.Signal(sig)
}

var killSignal os.Signal = syscall.SIGKILL
