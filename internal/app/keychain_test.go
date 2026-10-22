package app

import (
	"context"
	"encoding/hex"
	"strings"
	"sync"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
)

// fakeKeychain emulates the macOS `security` and Linux `secret-tool`
// commands the secrets store runs, keeping entries in memory.
type fakeKeychain struct {
	mu    sync.Mutex
	items map[string]string
}

func newFakeKeychain() *fakeKeychain { return &fakeKeychain{items: map[string]string{}} }

func (k *fakeKeychain) get(name string) (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.items[name]
	return v, ok
}

func (k *fakeKeychain) LookPath(name string) (string, error) { return "/usr/bin/" + name, nil }

func (k *fakeKeychain) Run(_ context.Context, cmd execx.Cmd) (execx.Result, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	arg := func(flag string) string {
		for i, a := range cmd.Args {
			if a == flag && i+1 < len(cmd.Args) {
				return cmd.Args[i+1]
			}
		}
		return ""
	}
	missing := func() (execx.Result, error) {
		res := execx.Result{ExitCode: 44, Stderr: []byte("The specified item could not be found in the keychain.")}
		if cmd.Name == "secret-tool" {
			res = execx.Result{ExitCode: 1}
		}
		return res, &execx.ExitError{Cmd: cmd, Result: res}
	}
	switch {
	case cmd.Name == "security" && len(cmd.Args) == 1 && cmd.Args[0] == "-i":
		var b strings.Builder
		if cmd.Stdin != nil {
			buf := make([]byte, 4096)
			for {
				n, err := cmd.Stdin.Read(buf)
				b.Write(buf[:n])
				if err != nil {
					break
				}
			}
		}
		f := strings.Fields(b.String())
		var name, hexValue string
		for i := range f {
			switch f[i] {
			case "-a":
				name = f[i+1]
			case "-X":
				hexValue = f[i+1]
			}
		}
		v, err := hex.DecodeString(hexValue)
		if err != nil {
			return execx.Result{}, err
		}
		k.items[name] = string(v)
		return execx.Result{}, nil
	case cmd.Name == "security" && cmd.Args[0] == "find-generic-password":
		v, ok := k.items[arg("-a")]
		if !ok {
			return missing()
		}
		return execx.Result{Stdout: []byte(v + "\n")}, nil
	case cmd.Name == "security" && cmd.Args[0] == "delete-generic-password":
		if _, ok := k.items[arg("-a")]; !ok {
			return missing()
		}
		delete(k.items, arg("-a"))
		return execx.Result{}, nil
	case cmd.Name == "secret-tool":
		name := arg("account")
		switch cmd.Args[0] {
		case "store":
			var b strings.Builder
			buf := make([]byte, 4096)
			for cmd.Stdin != nil {
				n, err := cmd.Stdin.Read(buf)
				b.Write(buf[:n])
				if err != nil {
					break
				}
			}
			k.items[name] = b.String()
			return execx.Result{}, nil
		case "lookup":
			v, ok := k.items[name]
			if !ok {
				return missing()
			}
			return execx.Result{Stdout: []byte(v)}, nil
		case "clear":
			delete(k.items, name)
			return execx.Result{}, nil
		}
	}
	return execx.Result{}, &execx.ExitError{Cmd: cmd, Result: execx.Result{ExitCode: 2, Stderr: []byte("fake keychain: unexpected command " + cmd.String())}}
}
