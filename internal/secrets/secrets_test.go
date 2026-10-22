package secrets

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
)

func TestResolve(t *testing.T) {
	t.Parallel()
	env := map[string]string{"MY_KEY": " sk-test \n"}
	s := &Store{GOOS: "darwin", Run: execx.NewFake(), Getenv: func(k string) string { return env[k] }}
	for ref, want := range map[string]string{"": "", "env:MY_KEY": "sk-test"} {
		if got, err := s.Resolve(t.Context(), ref); err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v", ref, got, err)
		}
	}
	if _, err := s.Resolve(t.Context(), "env:MISSING"); !errdefs.IsNotFound(err) || len(errdefs.Hints(err)) == 0 {
		t.Errorf("missing env = %v", err)
	}
	if _, err := s.Resolve(t.Context(), "vault:x"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Errorf("bad scheme = %v", err)
	}
}

func TestDarwinKeychain(t *testing.T) {
	t.Parallel()
	get := execx.Line("security", "find-generic-password", "-s", Service, "-a", "openai", "-w")
	f := execx.NewFake().Installed("security").
		On(execx.Line("security", "-i"), execx.FakeResponse{}).
		On(get, execx.FakeResponse{Stdout: "sk-secret\n"}).
		On(execx.Line("security", "delete-generic-password", "-s", Service, "-a", "openai"), execx.FakeResponse{ExitCode: 44, Stderr: "The specified item could not be found in the keychain."})
	s := &Store{GOOS: "darwin", Run: f, Getenv: func(string) string { return "" }}
	ctx := t.Context()

	value := `p@ss "word" with spaces`
	if err := s.Set(ctx, "openai", value); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Calls() {
		if strings.Contains(c, "word") {
			t.Fatalf("the secret leaked into a command line: %q", c)
		}
	}
	input := f.Inputs()[0]
	if !strings.Contains(input, "-X "+hex.EncodeToString([]byte(value))) || !strings.HasSuffix(input, "\n") {
		t.Fatalf("security -i input = %q", input)
	}
	if got, err := s.Resolve(ctx, "keychain:openai"); err != nil || got != "sk-secret" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if err := s.Delete(ctx, "openai"); err != nil {
		t.Fatalf("deleting a missing entry must succeed: %v", err)
	}

	f.On(get, execx.FakeResponse{ExitCode: 44, Stderr: "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain."})
	if _, err := s.Get(ctx, "openai"); !errdefs.IsNotFound(err) {
		t.Fatalf("missing entry = %v", err)
	}
	f.On(execx.Line("security", "-i"), execx.FakeResponse{Stderr: "security: SecKeychainItemCreateFromContent: User interaction is not allowed."})
	if err := s.Set(ctx, "openai", "x"); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("Set failure = %v", err)
	}
}

func TestLinuxSecretTool(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("secret-tool").
		On(execx.Line("secret-tool", "store", "--label=hangar gemini", "service", Service, "account", "gemini"), execx.FakeResponse{}).
		On(execx.Line("secret-tool", "lookup", "service", Service, "account", "gemini"), execx.FakeResponse{ExitCode: 1})
	s := &Store{GOOS: "linux", Run: f, Getenv: func(string) string { return "" }}
	if err := s.Set(t.Context(), "gemini", "AIza-test"); err != nil {
		t.Fatal(err)
	}
	if f.Inputs()[0] != "AIza-test" {
		t.Fatalf("secret-tool stdin = %q", f.Inputs()[0])
	}
	if _, err := s.Get(t.Context(), "gemini"); !errdefs.IsNotFound(err) {
		t.Fatalf("missing entry = %v", err)
	}
}

func TestValidation(t *testing.T) {
	t.Parallel()
	s := &Store{GOOS: "darwin", Run: execx.NewFake(), Getenv: func(string) string { return "" }}
	for _, name := range []string{"", "a b", "-flag", "x;rm"} {
		if err := s.Set(t.Context(), name, "v"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
			t.Errorf("Set(%q) = %v", name, err)
		}
	}
	if err := s.Set(t.Context(), "ok", "two\nlines"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Errorf("multi-line secret = %v", err)
	}
	if _, err := (&Store{GOOS: "plan9", Run: execx.NewFake()}).Get(t.Context(), "x"); !errdefs.Is(err, errdefs.KindNotImplemented) {
		t.Errorf("unsupported OS = %v", err)
	}
}
