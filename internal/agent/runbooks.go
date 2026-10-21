package agent

import (
	"embed"
	"io/fs"
	"math"
	"slices"
	"strings"
	"sync"
	"unicode"
)

//go:embed runbooks/*.md
var runbookFS embed.FS

// Runbook is a diagnosis and fix procedure.
type Runbook struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Rules []string `json:"rules"`
	Body  string   `json:"body"`

	terms map[string]int
	len   int
}

// RunbookIndex searches runbooks with BM25 ranking; a query naming a
// detection rule ranks that rule's runbook first.
type RunbookIndex struct {
	books []*Runbook
	df    map[string]int
	avg   float64
}

var (
	runbooksOnce sync.Once
	runbookIdx   *RunbookIndex
)

// Runbooks returns the embedded runbooks.
func Runbooks() *RunbookIndex {
	runbooksOnce.Do(func() {
		var books []*Runbook
		entries, _ := fs.ReadDir(runbookFS, "runbooks")
		for _, e := range entries {
			data, err := runbookFS.ReadFile("runbooks/" + e.Name())
			if err != nil {
				continue
			}
			books = append(books, parseRunbook(strings.TrimSuffix(e.Name(), ".md"), string(data)))
		}
		runbookIdx = NewRunbookIndex(books)
	})
	return runbookIdx
}

// NewRunbookIndex indexes runbooks.
func NewRunbookIndex(books []*Runbook) *RunbookIndex {
	idx := &RunbookIndex{books: books, df: map[string]int{}}
	total := 0
	for _, b := range books {
		b.terms = map[string]int{}
		for _, t := range tokenize(b.Title + " " + b.Title + " " + strings.Join(b.Rules, " ") + " " + b.Body) {
			b.terms[t]++
			b.len++
		}
		for t := range b.terms {
			idx.df[t]++
		}
		total += b.len
	}
	if len(books) > 0 {
		idx.avg = float64(total) / float64(len(books))
	}
	return idx
}

func parseRunbook(id, text string) *Runbook {
	b := &Runbook{ID: id, Body: strings.TrimSpace(text)}
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if head, body, ok := strings.Cut(rest, "\n---\n"); ok {
			b.Body = strings.TrimSpace(body)
			for line := range strings.SplitSeq(head, "\n") {
				k, v, _ := strings.Cut(line, ":")
				switch strings.TrimSpace(k) {
				case "title":
					b.Title = strings.TrimSpace(v)
				case "rules":
					b.Rules = strings.Fields(v)
				}
			}
		}
	}
	if b.Title == "" {
		b.Title = id
	}
	return b
}

// All returns every runbook.
func (idx *RunbookIndex) All() []*Runbook { return idx.books }

// ForRule returns the runbook for a detection rule.
func (idx *RunbookIndex) ForRule(rule string) *Runbook {
	for _, b := range idx.books {
		if slices.Contains(b.Rules, rule) {
			return b
		}
	}
	return nil
}

// Search returns up to n runbooks ranked by relevance.
func (idx *RunbookIndex) Search(query string, n int) []*Runbook {
	const k1, b = 1.2, 0.75
	q := tokenize(query)
	type hit struct {
		book  *Runbook
		score float64
	}
	var hits []hit
	N := float64(len(idx.books))
	for _, book := range idx.books {
		score := 0.0
		for _, t := range q {
			tf := float64(book.terms[t])
			if tf == 0 {
				continue
			}
			df := float64(idx.df[t])
			idf := math.Log(1 + (N-df+0.5)/(df+0.5))
			score += idf * tf * (k1 + 1) / (tf + k1*(1-b+b*float64(book.len)/idx.avg))
		}
		for _, r := range book.Rules {
			if strings.Contains(strings.ToLower(query), r) {
				score += 10
			}
		}
		if score > 0 {
			hits = append(hits, hit{book, score})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return 0
	})
	out := make([]*Runbook, 0, min(n, len(hits)))
	for i := 0; i < len(hits) && i < n; i++ {
		out = append(out, hits[i].book)
	}
	return out
}

var stopwords = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "or": true, "of": true, "to": true, "in": true,
	"is": true, "it": true, "on": true, "for": true, "with": true, "be": true, "as": true, "by": true, "at": true, "that": true,
}

// tokenize lowercases and splits text into searchable terms with a light
// plural/verb-suffix strip.
func tokenize(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := fields[:0]
	for _, f := range fields {
		if len(f) < 2 || stopwords[f] {
			continue
		}
		for _, suf := range []string{"ing", "ed", "es", "s"} {
			if len(f) > len(suf)+3 && strings.HasSuffix(f, suf) {
				f = strings.TrimSuffix(f, suf)
				break
			}
		}
		out = append(out, f)
	}
	return out
}
