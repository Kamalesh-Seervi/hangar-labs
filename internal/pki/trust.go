package pki

import (
	"context"
	"fmt"
	"runtime"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
)

// TrustPlan describes how to add or remove the CA in the OS trust store.
type TrustPlan struct {
	// Commands run directly by hangar (they may prompt for a password).
	Commands []execx.Cmd
	// Manual lists commands the user must run (e.g. needing sudo).
	Manual []string
	Notes  []string
}

// PlanTrust returns how to trust (or, with remove, untrust) the CA on goos.
func PlanTrust(ca *CA, goos string, remove bool) (TrustPlan, error) {
	path := ca.CertPath()
	switch goos {
	case "darwin":
		var cmd execx.Cmd
		if remove {
			cmd = execx.Cmd{Name: "security", Args: []string{"remove-trusted-cert", path}}
		} else {
			// The login keychain: no sudo needed; macOS asks for confirmation.
			cmd = execx.Cmd{Name: "security", Args: []string{"add-trusted-cert", "-r", "trustRoot", "-k", loginKeychain(), path}}
		}
		return TrustPlan{
			Commands: []execx.Cmd{cmd},
			Notes:    []string{"Firefox keeps its own trust store: import the certificate in Settings → Privacy & Security → Certificates."},
		}, nil
	case "linux":
		if remove {
			return TrustPlan{Manual: []string{
				"sudo rm -f /usr/local/share/ca-certificates/hangar-ca.crt && sudo update-ca-certificates --fresh   # Debian/Ubuntu",
				"sudo rm -f /etc/pki/ca-trust/source/anchors/hangar-ca.crt && sudo update-ca-trust   # Fedora/RHEL",
			}}, nil
		}
		return TrustPlan{
			Manual: []string{
				fmt.Sprintf("sudo cp %s /usr/local/share/ca-certificates/hangar-ca.crt && sudo update-ca-certificates   # Debian/Ubuntu", path),
				fmt.Sprintf("sudo cp %s /etc/pki/ca-trust/source/anchors/hangar-ca.crt && sudo update-ca-trust   # Fedora/RHEL", path),
			},
			Notes: []string{"Chrome and Firefox on Linux use NSS: certutil -d sql:$HOME/.pki/nssdb -A -t C,, -n hangar -i " + path},
		}, nil
	default:
		return TrustPlan{}, errdefs.Newf(errdefs.KindNotImplemented, "adding the CA to the trust store is not supported on %s", goos)
	}
}

// ApplyTrust runs the plan's automatic commands.
func ApplyTrust(ctx context.Context, run execx.Runner, plan TrustPlan) error {
	for _, cmd := range plan.Commands {
		if _, err := run.Run(ctx, cmd); err != nil {
			return errdefs.WithHint(fmt.Errorf("%s: %w", cmd, err), "you can run the command yourself; it needs your login password")
		}
	}
	return nil
}

// HostGOOS is the operating system hangar runs on.
func HostGOOS() string { return runtime.GOOS }

func loginKeychain() string { return "login.keychain" }
