package redact

import (
	"strings"
	"testing"
)

// Token-shaped test values are assembled at runtime so secret scanners
// (and GitHub push protection) never see them as literals.
func tok(prefix string, n int) string {
	const alphabet = "aB3dE5fG7hJ9kL2mN4pQ6rS8tU1vW0xYz"
	var b strings.Builder
	b.WriteString(prefix)
	for i := range n {
		b.WriteByte(alphabet[(i*7+3)%len(alphabet)])
	}
	return b.String()
}

func TestRedactsSecrets(t *testing.T) {
	t.Parallel()
	jwt := "eyJ" + tok("", 20) + ".eyJ" + tok("", 30) + "." + tok("", 40)
	cases := map[string]string{
		"pem":         "key:\n-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA\n-----END RSA PRIVATE KEY-----\nafter",
		"pem cut off": "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC",
		"jwt":         "Authorization header was " + jwt,
		"aws":         "using AKIA" + strings.ToUpper(tok("", 16)) + " for s3",
		"github":      "GITHUB=" + tok("gh"+"p_", 36),
		"github pat":  tok("github"+"_pat_", 40),
		"google":      "key " + tok("AI"+"za", 35),
		"openai":      "OPENAI " + tok("sk-"+"proj-", 40),
		"anthropic":   tok("sk-"+"ant-", 40),
		"slack":       tok("xo"+"xb-", 30),
		"url creds":   "dial postgres://app:" + tok("", 12) + "@db.svc:5432/app failed",
		"bearer":      "curl -H 'Authorization: Bearer " + tok("", 30) + "'",
		"yaml":        "password: " + tok("", 10),
		"json":        `{"client_secret": "` + tok("", 18) + `"}`,
		"env":         "DB_PASSWORD=" + tok("", 9),
		"api key":     "x-api-key: " + tok("", 24),
		"entropy":     "token-less blob " + tok("", 48) + " end",
	}
	for name, in := range cases {
		out := String(in)
		if !strings.Contains(out, Marker) {
			t.Errorf("%s: nothing redacted in %q", name, out)
		}
		for _, field := range strings.FieldsFunc(in, func(r rune) bool { return strings.ContainsRune(" \n'\"={}:@", r) }) {
			if len(field) >= 16 && strings.Contains(out, field) && looksSecretish(field) {
				t.Errorf("%s: %q survived in %q", name, field, out)
			}
		}
	}
}

// looksSecretish limits the survival check to the generated secret parts.
func looksSecretish(s string) bool {
	return strings.ContainsAny(s, "3579") && !strings.Contains(s, "BEGIN")
}

func TestKeepsKubernetesOutput(t *testing.T) {
	t.Parallel()
	keep := []string{
		"secretName: podinfo-tls",
		"existingSecret: gitea-admin",
		"automountServiceAccountToken: false",
		"tokenExpirationSeconds: 3600",
		`"passwordKey": "password"`,
		"image: ghcr.io/stefanprodan/podinfo@sha256:" + strings.Repeat("ab12", 16),
		"pod/podinfo-6c6d997674-74nwd uid 6f1c2b8e-1a2b-4c3d-9e8f-0a1b2c3d4e5f",
		"/var/lib/kubelet/pods/abc/volumes/kubernetes.io~projected/kube-api-access",
		"Back-off restarting failed container podinfo in pod podinfo-6c6d997674-74nwd_podinfo",
		"author: jane",
		"input_tokens: 1234",
	}
	for _, in := range keep {
		if out := String(in); out != in {
			t.Errorf("over-redacted:\n  in:  %s\n  out: %s", in, out)
		}
	}
}

func TestIdempotent(t *testing.T) {
	t.Parallel()
	in := "password: " + tok("", 12) + " url=https://u:" + tok("", 12) + "@h/x " + tok("sk-", 30)
	once := String(in)
	if twice := String(once); twice != once {
		t.Fatalf("not idempotent:\n%s\n%s", once, twice)
	}
}

func TestPseudonymize(t *testing.T) {
	t.Parallel()
	r := &Redactor{Pseudonymize: true}
	out := r.Redact("10.244.1.7 -> 10.96.0.10, again 10.244.1.7; mail Ops@Example.com and ops@example.com; local 127.0.0.1")
	want := "[ip-1] -> [ip-2], again [ip-1]; mail [email-1] and [email-1]; local 127.0.0.1"
	if out != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
	if out := r.Redact("10.96.0.10"); out != "[ip-2]" {
		t.Fatalf("placeholders must be stable across calls: %s", out)
	}
	if out := String("10.244.1.7"); out != "10.244.1.7" {
		t.Fatalf("plain redaction must keep IPs: %s", out)
	}
}

func FuzzRedact(f *testing.F) {
	f.Add("password: hunter2 and " + tok("sk-", 30))
	f.Add("-----BEGIN PRIVATE KEY-----\nabc")
	f.Add("https://user:pass@host/path 10.0.0.1 a@b.io")
	f.Fuzz(func(t *testing.T, s string) {
		r := &Redactor{Pseudonymize: true}
		out := r.Redact(s)
		if again := r.Redact(out); again != out {
			t.Fatalf("not idempotent: %q -> %q -> %q", s, out, again)
		}
		secret := tok("sk-", 32)
		if got := String(s + " " + secret + " " + s); strings.Contains(got, secret) {
			t.Fatalf("embedded key survived: %q", got)
		}
	})
}

func BenchmarkRedact(b *testing.B) {
	line := "2026-10-16T13:20:37Z INFO pod/podinfo-6c6d997674-74nwd ready on 10.244.1.7 image ghcr.io/stefanprodan/podinfo:6.15.0\n"
	text := strings.Repeat(line, 200)
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for range b.N {
		_ = String(text)
	}
}
