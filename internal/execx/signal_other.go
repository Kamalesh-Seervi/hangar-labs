//go:build !unix

package execx

import "os"

func signalGroup(p *os.Process, sig os.Signal) error {
	if p == nil {
		return nil
	}
	return p.Signal(sig)
}

var killSignal os.Signal = os.Kill
