// Package redact removes secrets from text before it reaches a language
// model, a log or an exported report.
//
// Detection is layered: well-known credential formats (private keys, JWTs,
// cloud and Git tokens), credentials in URLs and HTTP headers, assignments to
// sensitive-looking keys, and finally long high-entropy strings. In
// pseudonymize mode, email and IP addresses are replaced with stable
// placeholders ("[ip-1]"), so a model can still tell that two log lines
// mention the same host.
package redact

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Marker prefixes every replacement, so redaction is idempotent and
// recognizable.
const Marker = "[REDACTED"

type rule struct {
	// hints are lowercase substrings, one of which must occur for re to
	// possibly match: a cheap pre-filter that skips most regex scans.
	hints []string
	re    *regexp.Regexp
	repl  string
}

// Ordered: specific formats first, generic shapes last.
var rules = []rule{
	{[]string{"private key-----"}, regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`), "[REDACTED:private-key]"},
	{[]string{"eyj"}, regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), "[REDACTED:jwt]"},
	{[]string{"akia", "asia"}, regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`), "[REDACTED:aws-key]"},
	{[]string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b|\bgithub_pat_[A-Za-z0-9_]{30,}\b`), "[REDACTED:github-token]"},
	{[]string{"glpat-"}, regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`), "[REDACTED:gitlab-token]"},
	{[]string{"aiza"}, regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`), "[REDACTED:google-api-key]"},
	{[]string{"ya29."}, regexp.MustCompile(`\bya29\.[0-9A-Za-z_-]{20,}`), "[REDACTED:google-oauth-token]"},
	{[]string{"sk-"}, regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}\b`), "[REDACTED:api-key]"},
	{[]string{"xox"}, regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}\b`), "[REDACTED:slack-token]"},
	{[]string{"dt0"}, regexp.MustCompile(`\bdt0[a-z][0-9]{2}\.[A-Z0-9]{24}\.[A-Z0-9]{64}\b`), "[REDACTED:dynatrace-token]"},
	// user:password@ in URLs keeps the scheme and user for context.
	{[]string{"://"}, regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+):[^/\s@]+@`), "$1:[REDACTED]@"},
	{[]string{"bearer", "basic", "token"}, regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)?(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{12,}`), "$1$2 [REDACTED]"},
}

var (
	// key: value, key=value and "key": "value" where the key looks sensitive.
	assignRE = regexp.MustCompile(`(?i)("?([a-z0-9_.-]*(?:passw(?:or)?d|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credentials?)[a-z0-9_.-]*)"?)(\s*[:=]\s*)("?)([^\s"',;}\]]{4,})`)
	// Keys whose values name or describe a secret rather than hold one.
	referenceKeyRE = regexp.MustCompile(`(?i)(name|ref|refs|file|path|dir|env|count|length|ttl|seconds|expiry|expiration|expires|enabled|type|mode|version|namespace)$`)
	// Names of keys inside a Secret, as in passwordKey: admin-password.
	dataKeyNameRE = regexp.MustCompile(`^[a-z][a-z._-]*$`)
	plainValueRE  = regexp.MustCompile(`(?i)^(true|false|null|nil|none|yes|no|on|off|-?[0-9]+(\.[0-9]+)?[a-z]{0,2})$`)
	k8sNameRE     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

	emailRE = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)
	ipv4RE  = regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])\b`)
)

// Redactor redacts text. The zero value redacts secrets only; it is safe for
// concurrent use.
type Redactor struct {
	// Pseudonymize also replaces email and IP addresses (except loopback)
	// with stable placeholders.
	Pseudonymize bool

	mu    sync.Mutex
	names map[string]string
	count map[string]int
}

// String redacts secrets with a zero Redactor.
func String(s string) string {
	var r Redactor
	return r.Redact(s)
}

// sensitiveWords pre-filter assignRE.
var sensitiveWords = []string{"passw", "secret", "token", "key", "credential"}

// Redact returns s with secrets replaced.
func (r *Redactor) Redact(s string) string {
	// Replacements only remove text, so hints found in the original remain
	// a superset of what can still match.
	lower := strings.ToLower(s)
	for _, ru := range rules {
		if containsAny(lower, ru.hints) {
			s = ru.re.ReplaceAllString(s, ru.repl)
		}
	}
	if containsAny(lower, sensitiveWords) {
		s = assignRE.ReplaceAllStringFunc(s, redactAssignment)
	}
	s = redactHighEntropy(s)
	if r.Pseudonymize {
		s = emailRE.ReplaceAllStringFunc(s, func(m string) string { return r.pseudonym("email", strings.ToLower(m)) })
		s = ipv4RE.ReplaceAllStringFunc(s, func(m string) string {
			if strings.HasPrefix(m, "127.") || m == "0.0.0.0" {
				return m
			}
			return r.pseudonym("ip", m)
		})
	}
	return s
}

// redactAssignment blanks the value of a sensitive-looking assignment unless
// it is clearly not a secret: a boolean or number, a reference to a secret
// (secretName: tls-cert), a placeholder, or already redacted.
func redactAssignment(m string) string {
	g := assignRE.FindStringSubmatch(m)
	key, value := g[2], g[5]
	switch {
	case strings.HasPrefix(value, Marker), strings.HasPrefix(value, "${"), strings.HasPrefix(value, "$("),
		strings.HasPrefix(value, "<"), plainValueRE.MatchString(value), referenceKeyRE.MatchString(key):
		return m
	case strings.HasSuffix(strings.ToLower(key), "secret") && strings.Contains(value, "-") && k8sNameRE.MatchString(value):
		return m // existingSecret: gitea-admin
	case strings.HasSuffix(strings.ToLower(key), "key") && dataKeyNameRE.MatchString(value):
		return m // passwordKey: password
	}
	return g[1] + g[3] + g[4] + "[REDACTED]"
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func (r *Redactor) pseudonym(kind, value string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.names == nil {
		r.names, r.count = map[string]string{}, map[string]int{}
	}
	key := kind + "\x00" + value
	if n, ok := r.names[key]; ok {
		return n
	}
	r.count[kind]++
	n := "[" + kind + "-" + strconv.Itoa(r.count[kind]) + "]"
	r.names[key] = n
	return n
}

// minTokenLen is the shortest run of token characters checked for entropy.
const minTokenLen = 32

func isTokenChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '+' || c == '/' || c == '_' || c == '=' || c == '-'
}

// redactHighEntropy replaces random-looking runs of token characters. A
// hand-written scan: a {32,} regex repetition is an order of magnitude slower.
func redactHighEntropy(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		if !isTokenChar(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && isTokenChar(s[j]) {
			j++
		}
		if j-i >= minTokenLen && looksSecret(s[i:j]) {
			if b.Len() == 0 {
				b.Grow(len(s))
			}
			b.WriteString(s[last:i])
			b.WriteString("[REDACTED:high-entropy]")
			last = j
		}
		i = j
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// looksSecret flags random-looking tokens while sparing the long strings
// that are common and harmless in Kubernetes output: hex digests, paths, and
// dashed or underscored identifiers.
func looksSecret(tok string) bool {
	if isHex(tok) || strings.Count(tok, "-") >= 3 || strings.Count(tok, "/") >= 3 || strings.Count(tok, "_") >= 4 {
		return false
	}
	var lower, upper, digit bool
	for _, c := range tok {
		switch {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= '0' && c <= '9':
			digit = true
		}
	}
	return lower && upper && digit && entropy(tok) >= 4.2
}

func isHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// entropy is the Shannon entropy of s in bits per character.
func entropy(s string) float64 {
	var freq [256]int
	for i := range len(s) {
		freq[s[i]]++
	}
	n := float64(len(s))
	var h float64
	for _, c := range &freq {
		if c > 0 {
			p := float64(c) / n
			h -= p * math.Log2(p)
		}
	}
	return h
}
