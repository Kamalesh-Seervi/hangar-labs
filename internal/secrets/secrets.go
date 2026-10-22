// Package secrets resolves secret references ("env:VAR", "keychain:name")
// and manages hangar's entries in the OS keychain: the macOS login keychain
// via security(1), or the freedesktop Secret Service via secret-tool(1).
//
// Secret values never appear in command lines (they would be visible in
// process listings), in logs or in hangar's files.
package secrets

import (
	"context"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
)

// Service is the keychain service name of every hangar entry.
const Service = "hangar"

// Store reads and writes secrets.
type Store struct {
	GOOS   string
	Run    execx.Runner
	Getenv func(string) string
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func checkName(name string) error {
	if !nameRE.MatchString(name) {
		return errdefs.Newf(errdefs.KindInvalidArgument, "invalid secret name %q (letters, digits, '.', '_' and '-')", name)
	}
	return nil
}

// Resolve returns the value a reference points at. An empty reference
// resolves to an empty value.
func (s *Store) Resolve(ctx context.Context, ref string) (string, error) {
	scheme, name, err := config.ParseSecretRef(ref)
	if err != nil {
		return "", errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	switch scheme {
	case "":
		return "", nil
	case "env":
		v := strings.TrimSpace(s.Getenv(name))
		if v == "" {
			return "", errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "environment variable %s is empty", name),
				"export "+name+", or store the key in the keychain with 'hangar ai login'")
		}
		return v, nil
	default:
		return s.Get(ctx, name)
	}
}

// Get reads a keychain entry.
func (s *Store) Get(ctx context.Context, name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	var cmd execx.Cmd
	switch s.GOOS {
	case "darwin":
		cmd = execx.Cmd{Name: "security", Args: []string{"find-generic-password", "-s", Service, "-a", name, "-w"}}
	case "linux":
		cmd = execx.Cmd{Name: "secret-tool", Args: []string{"lookup", "service", Service, "account", name}}
	default:
		return "", unsupported(s.GOOS)
	}
	res, err := s.Run.Run(ctx, cmd)
	value := strings.TrimRight(string(res.Stdout), "\r\n")
	if err != nil || value == "" {
		if err == nil || isMissing(err) {
			return "", errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "no keychain entry %q (service %s)", name, Service),
				"store it with 'hangar ai login'")
		}
		return "", s.classify(err)
	}
	return value, nil
}

// Set creates or replaces a keychain entry.
func (s *Store) Set(ctx context.Context, name, value string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if value == "" || strings.ContainsAny(value, "\r\n") {
		return errdefs.New(errdefs.KindInvalidArgument, "the secret must be a single non-empty line")
	}
	var cmd execx.Cmd
	switch s.GOOS {
	case "darwin":
		// Interactive mode reads the command from stdin; -X takes the value as
		// hex, which needs no quoting.
		line := "add-generic-password -U -s " + Service + " -a " + name + " -l hangar-" + name + " -X " + hex.EncodeToString([]byte(value)) + "\n"
		cmd = execx.Cmd{Name: "security", Args: []string{"-i"}, Stdin: strings.NewReader(line)}
	case "linux":
		cmd = execx.Cmd{Name: "secret-tool", Args: []string{"store", "--label=hangar " + name, "service", Service, "account", name}, Stdin: strings.NewReader(value)}
	default:
		return unsupported(s.GOOS)
	}
	res, err := s.Run.Run(ctx, cmd)
	if err != nil {
		return s.classify(err)
	}
	// security -i reports command failures on stderr but still exits 0.
	if msg := strings.TrimSpace(string(res.Stderr)); s.GOOS == "darwin" && msg != "" {
		return errdefs.Newf(errdefs.KindUnavailable, "storing %q in the keychain: %s", name, execx.FirstLine(res.Stderr))
	}
	return nil
}

// Delete removes a keychain entry; a missing entry is not an error.
func (s *Store) Delete(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	var cmd execx.Cmd
	switch s.GOOS {
	case "darwin":
		cmd = execx.Cmd{Name: "security", Args: []string{"delete-generic-password", "-s", Service, "-a", name}}
	case "linux":
		cmd = execx.Cmd{Name: "secret-tool", Args: []string{"clear", "service", Service, "account", name}}
	default:
		return unsupported(s.GOOS)
	}
	if _, err := s.Run.Run(ctx, cmd); err != nil && !isMissing(err) {
		return s.classify(err)
	}
	return nil
}

// isMissing recognizes "no such item": security exits 44, secret-tool 1
// with nothing on stderr.
func isMissing(err error) bool {
	var ee *execx.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	msg := strings.ToLower(string(ee.Result.Stderr))
	return ee.Result.ExitCode == 44 || strings.Contains(msg, "could not be found") ||
		(ee.Cmd.Name == "secret-tool" && ee.Result.ExitCode == 1 && strings.TrimSpace(msg) == "")
}

func (s *Store) classify(err error) error {
	if errdefs.IsNotFound(err) { // the tool itself is missing
		hint := "install libsecret-tools (secret-tool), or use env:VAR references instead"
		if s.GOOS == "darwin" {
			hint = "use env:VAR references instead"
		}
		return errdefs.WithHint(err, hint)
	}
	return errdefs.Wrap(errdefs.KindUnavailable, err)
}

func unsupported(goos string) error {
	return errdefs.WithHint(errdefs.Newf(errdefs.KindNotImplemented, "the keychain is not supported on %s", goos),
		"use env:VAR secret references")
}
