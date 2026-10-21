// Package logmine clusters log lines into templates with Drain (He et al.,
// "Drain: An Online Log Parsing Approach with Fixed Depth Tree", ICWS 2017).
//
// Each line is tokenized with its variable parts masked (numbers, IDs, IP
// addresses, hashes, durations; in key=value tokens only the value), routed
// through a tree by token count and leading tokens, and merged into the
// most similar template at the leaf, where differing tokens become <*>.
// Thousands of lines reduce to a handful of templates with counts, which is
// what an operator, or a language model with a token budget, can read.
package logmine

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Wildcard marks a variable token in a template.
const Wildcard = "<*>"

// Config tunes the miner; zero values select defaults.
type Config struct {
	// Depth is how many leading tokens route a line (default 1). Routing on
	// more tokens is faster but never merges lines whose second word varies
	// ("user alice logged in", "user bob logged in").
	Depth int
	// Similarity is the share of equal tokens a line needs to join a
	// template (default 0.4).
	Similarity float64
	// MaxChildren bounds the branches per tree node (default 100); further
	// tokens share a wildcard branch.
	MaxChildren int
	// MaxClusters bounds memory (default 1000); lines that would start a
	// new template beyond it are counted in an overflow cluster.
	MaxClusters int
	// MaxTokens cuts long lines (default 48).
	MaxTokens int
}

func (c Config) withDefaults() Config {
	if c.Depth <= 0 {
		c.Depth = 1
	}
	if c.Similarity <= 0 || c.Similarity > 1 {
		c.Similarity = 0.4
	}
	if c.MaxChildren <= 0 {
		c.MaxChildren = 100
	}
	if c.MaxClusters <= 0 {
		c.MaxClusters = 1000
	}
	if c.MaxTokens <= 0 {
		c.MaxTokens = 48
	}
	return c
}

// Cluster is a template and the lines it absorbed.
type Cluster struct {
	ID     int
	Tokens []string
	Count  int
	// Sample is the first line seen, cut to sampleLen bytes.
	Sample      string
	First, Last time.Time
	// Tags counts lines by the tag they were added with (a pod revision,
	// "before" or "after" a change).
	Tags map[string]int
}

// Template is the cluster's pattern, variable tokens shown as <*>.
func (c *Cluster) Template() string { return strings.Join(c.Tokens, " ") }

type node struct {
	children map[string]*node
	clusters []*Cluster
}

// Miner mines lines into clusters. It is not safe for concurrent use.
type Miner struct {
	cfg      Config
	byLength map[int]*node
	clusters []*Cluster
	overflow *Cluster
	buf      []string
}

// New returns a miner.
func New(cfg Config) *Miner {
	return &Miner{cfg: cfg.withDefaults(), byLength: map[int]*node{}}
}

const (
	sampleLen = 300
	maxLine   = 4096
)

// Add mines a line, recording its time and an optional tag, and returns
// its cluster (nil for a blank line).
func (m *Miner) Add(line string, at time.Time, tag string) *Cluster {
	m.buf = Tokenize(m.buf[:0], line, m.cfg.MaxTokens)
	toks := m.buf
	if len(toks) == 0 {
		return nil
	}
	leaf := m.leaf(toks)
	c := m.best(leaf, toks)
	switch {
	case c != nil:
		merge(c.Tokens, toks)
	case len(m.clusters) >= m.cfg.MaxClusters:
		if m.overflow == nil {
			m.overflow = &Cluster{ID: 0, Tokens: []string{"(other", "lines)"}, Sample: cut(line, sampleLen)}
		}
		c = m.overflow
	default:
		c = &Cluster{ID: len(m.clusters) + 1, Tokens: slices.Clone(toks), Sample: cut(line, sampleLen)}
		leaf.clusters = append(leaf.clusters, c)
		m.clusters = append(m.clusters, c)
	}
	c.Count++
	if !at.IsZero() {
		if c.First.IsZero() || at.Before(c.First) {
			c.First = at
		}
		if at.After(c.Last) {
			c.Last = at
		}
	}
	if tag != "" {
		if c.Tags == nil {
			c.Tags = map[string]int{}
		}
		c.Tags[tag]++
	}
	return c
}

// Clusters returns the clusters by descending count (overflow last).
func (m *Miner) Clusters() []*Cluster {
	out := slices.Clone(m.clusters)
	slices.SortStableFunc(out, func(a, b *Cluster) int { return b.Count - a.Count })
	if m.overflow != nil {
		out = append(out, m.overflow)
	}
	return out
}

// Lines is the number of lines mined.
func (m *Miner) Lines() int {
	n := 0
	for _, c := range m.clusters {
		n += c.Count
	}
	if m.overflow != nil {
		n += m.overflow.Count
	}
	return n
}

// leaf routes tokens by count, then by leading tokens.
func (m *Miner) leaf(toks []string) *node {
	n := m.byLength[len(toks)]
	if n == nil {
		n = &node{}
		m.byLength[len(toks)] = n
	}
	for d := 0; d < m.cfg.Depth && d < len(toks); d++ {
		k := toks[d]
		if n.children == nil {
			n.children = map[string]*node{}
		}
		next, ok := n.children[k]
		if !ok {
			if len(n.children) >= m.cfg.MaxChildren {
				k = Wildcard
				next = n.children[k]
			}
			if next == nil {
				next = &node{}
				n.children[k] = next
			}
		}
		n = next
	}
	return n
}

// best returns the most similar cluster at a leaf, if similar enough. Ties
// go to the more general template (more wildcards).
func (m *Miner) best(leaf *node, toks []string) *Cluster {
	var (
		best       *Cluster
		bestSim    = -1.0
		bestParams = -1
	)
	for _, c := range leaf.clusters {
		sim, params := similarity(c.Tokens, toks)
		if sim > bestSim || (sim == bestSim && params > bestParams) {
			best, bestSim, bestParams = c, sim, params
		}
	}
	if best == nil || bestSim < m.cfg.Similarity {
		return nil
	}
	return best
}

// similarity is the share of positions where the template and the line
// agree; positions where only the template has a wildcard are parameters.
func similarity(tmpl, toks []string) (float64, int) {
	same, params := 0, 0
	for i, t := range tmpl {
		switch t {
		case toks[i]:
			same++
		case Wildcard:
			params++
		}
	}
	return float64(same) / float64(len(tmpl)), params
}

// merge turns the template's disagreeing positions into wildcards.
func merge(tmpl, toks []string) {
	for i := range tmpl {
		if tmpl[i] != toks[i] {
			tmpl[i] = Wildcard
		}
	}
}

// Tokenize appends the masked tokens of line to dst. Leading timestamps
// are dropped (klog headers keep their severity letter), JSON lines are
// reduced to their level, message and error, and at most max tokens are
// kept.
func Tokenize(dst []string, line string, max int) []string {
	line = cut(strings.TrimSpace(line), maxLine)
	if strings.HasPrefix(line, "{") {
		if s, ok := jsonText(line); ok {
			line = s
		}
	}
	first := true
	skipped := 0
	for tok := range strings.FieldsSeq(line) {
		if len(dst) == max {
			break
		}
		if first {
			first = false
			if sev, ok := klogSeverity(tok); ok {
				dst = append(dst, sev)
				skipped = -2 // the time and thread ID follow
				continue
			}
		}
		if skipped < 0 {
			skipped++
			continue
		}
		if len(dst) == 0 && skipped < 2 && timestampLike(tok) {
			skipped++
			continue
		}
		dst = append(dst, mask(tok))
	}
	return dst
}

// punct surrounds tokens without being part of their value.
const punct = `"'()[]{}<>,;:.!?`

// mask replaces a variable token with Wildcard, keeping surrounding
// punctuation ("10.0.0.1:5432:" becomes "<*>:") and the key of a
// key=value token.
func mask(tok string) string {
	if i := strings.IndexByte(tok, '='); i > 0 && i < len(tok)-1 {
		if variable(strings.Trim(tok[i+1:], punct)) {
			return tok[:i+1] + Wildcard
		}
		return tok
	}
	core := strings.Trim(tok, punct)
	if !variable(core) {
		return tok
	}
	if len(core) == len(tok) {
		return Wildcard
	}
	start := strings.Index(tok, core)
	return tok[:start] + Wildcard + tok[start+len(core):]
}

// variable reports whether a token (without surrounding punctuation) looks
// like data rather than words: digit-heavy (numbers, IPs, durations, sizes,
// IDs), or long with digits and dashes (generated names such as pods).
// Code locations such as reflector.go:123 stay.
func variable(core string) bool {
	digits, alnum, dashes := 0, 0, 0
	for i := range len(core) {
		switch c := core[i]; {
		case c >= '0' && c <= '9':
			digits++
			alnum++
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			alnum++
		case c == '-':
			dashes++
		}
	}
	if digits == 0 {
		return false
	}
	return digits*10 >= alnum*3 || (len(core) >= 16 && dashes > 0)
}

// timestampLike matches dates and times such as 2024-01-02T15:04:05Z,
// 2024/01/02 and 15:04:05.123.
func timestampLike(tok string) bool {
	core := strings.Trim(tok, "[]()")
	if len(core) < 5 || core[0] < '0' || core[0] > '9' {
		return false
	}
	digits, seps := 0, 0
	for i := range len(core) {
		switch c := core[i]; {
		case c >= '0' && c <= '9':
			digits++
		case c == '-' || c == ':' || c == '/' || c == '.' || c == 'T' || c == 'Z' || c == '+' || c == ',':
			seps++
		default:
			return false
		}
	}
	return seps > 0 && digits*10 >= len(core)*6
}

// klogSeverity recognizes the klog header's first token, like E0102.
func klogSeverity(tok string) (string, bool) {
	if len(tok) != 5 || !strings.ContainsRune("IWEF", rune(tok[0])) {
		return "", false
	}
	for i := 1; i < 5; i++ {
		if tok[i] < '0' || tok[i] > '9' {
			return "", false
		}
	}
	return tok[:1], true
}

// jsonText reduces a structured log line to "level message error".
func jsonText(line string) (string, bool) {
	var v struct {
		Level    string `json:"level"`
		Lvl      string `json:"lvl"`
		Severity string `json:"severity"`
		Msg      string `json:"msg"`
		Message  string `json:"message"`
		Error    any    `json:"error"`
		Err      any    `json:"err"`
	}
	if json.Unmarshal([]byte(line), &v) != nil {
		return "", false
	}
	msg := firstOf(v.Msg, v.Message)
	if msg == "" {
		return "", false
	}
	parts := []string{firstOf(v.Level, v.Lvl, v.Severity), msg}
	for _, e := range []any{v.Error, v.Err} {
		if s, ok := e.(string); ok && s != "" {
			parts = append(parts, "error="+s)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " ")), true
}

func firstOf(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// cut shortens s to at most n bytes without splitting a UTF-8 sequence.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
