//go:build !unix

package execx

import "os/exec"

func isolate(*exec.Cmd) {}
