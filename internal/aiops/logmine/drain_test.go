package logmine

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTokenize(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		"2024-05-01T10:00:00.123Z INFO connected to 10.0.0.12:5432 in 35ms":                    "INFO connected to <*> in <*>",
		"[2024-05-01 10:00:00] ERROR dial tcp 10.0.0.1:53: no such host":                       "ERROR dial tcp <*>: no such host",
		"E0501 10:00:00.123456       1 reflector.go:123] watch failed":                         "E reflector.go:123] watch failed",
		`{"level":"error","ts":1714557600.1,"msg":"query failed","error":"timeout after 30s"}`: "error query failed error=timeout after <*>",
		`{"msg":"no level"}`:                                        "no level",
		`{"not":"a log"}`:                                           `{"not":"a log"}`,
		"took=35ms user=alice status=500 path=/api/v1":              "took=<*> user=alice status=<*> path=/api/v1",
		"pod web-666ff49568-w5zhl uid 3f2c9a1e-8b7d-4c6e-9f00-aa11": "pod <*> uid <*>",
		"GET /healthz HTTP/1.1 200":                                 "GET /healthz <*> <*>",
		"retrying (attempt 3) in 250ms...":                          "retrying (attempt <*>) in <*>...",
		"   ":                                                       "",
	} {
		if got := strings.Join(Tokenize(nil, line, 48), " "); got != want {
			t.Errorf("Tokenize(%q)\n got %q\nwant %q", line, got, want)
		}
	}
	if n := len(Tokenize(nil, strings.Repeat("word ", 100), 10)); n != 10 {
		t.Fatalf("max tokens = %d", n)
	}
}

func TestMiner(t *testing.T) {
	t.Parallel()
	m := New(Config{})
	at := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	lines := []string{
		"connected to 10.0.0.1:5432 in 35ms",
		"user alice logged in",
		"connected to 10.0.0.2:5432 in 120ms",
		"user bob logged in",
		"failed to connect: connection refused",
		"user carol logged in",
		"",
		"connected to 10.0.0.3:5432 in 7ms",
	}
	for i, l := range lines {
		tag := "before"
		if i >= 4 {
			tag = "after"
		}
		m.Add(l, at.Add(time.Duration(i)*time.Second), tag)
	}
	got := m.Clusters()
	if len(got) != 3 || m.Lines() != 7 {
		t.Fatalf("clusters = %d, lines = %d", len(got), m.Lines())
	}
	want := []struct {
		tmpl          string
		count         int
		before, after int
	}{
		{"connected to <*> in <*>", 3, 2, 1},
		{"user <*> logged in", 3, 2, 1},
		{"failed to connect: connection refused", 1, 0, 1},
	}
	for i, w := range want {
		c := got[i]
		if c.Template() != w.tmpl || c.Count != w.count || c.Tags["before"] != w.before || c.Tags["after"] != w.after {
			t.Errorf("cluster %d = %q ×%d %v, want %q ×%d", i, c.Template(), c.Count, c.Tags, w.tmpl, w.count)
		}
	}
	if c := got[0]; c.Sample != lines[0] || !c.First.Equal(at) || !c.Last.Equal(at.Add(7*time.Second)) {
		t.Fatalf("first cluster = %+v", c)
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	m := New(Config{MaxClusters: 2})
	m.Add("alpha one", time.Time{}, "")
	m.Add("beta two words here", time.Time{}, "")
	m.Add("gamma three", time.Time{}, "")
	m.Add("delta four five six seven", time.Time{}, "")
	cs := m.Clusters()
	if len(cs) != 3 || cs[2].ID != 0 || cs[2].Count != 2 || m.Lines() != 4 {
		t.Fatalf("overflow: %d clusters, last %+v", len(cs), cs[len(cs)-1])
	}

	// Past MaxChildren, new leading tokens share a wildcard branch, where
	// similar lines still merge.
	m = New(Config{MaxChildren: 2})
	for _, l := range []string{"a x y z", "b x y z", "c x y z", "d x y z"} {
		m.Add(l, time.Time{}, "")
	}
	cs = m.Clusters()
	if len(cs) != 3 || cs[0].Template() != "<*> x y z" || cs[0].Count != 2 {
		t.Fatalf("wildcard branch: %d clusters, first %q ×%d", len(cs), cs[0].Template(), cs[0].Count)
	}
}

func FuzzMiner(f *testing.F) {
	f.Add("connected to 10.0.0.1 in 3ms\nuser bob logged in\n{\"msg\":\"x\"}")
	f.Add("E0102 15:04:05.000000 1 a.go:1] boom\n\n\x00\xff=")
	f.Fuzz(func(t *testing.T, in string) {
		m := New(Config{MaxClusters: 50})
		n := 0
		for line := range strings.SplitSeq(in, "\n") {
			if m.Add(line, time.Time{}, "t") != nil {
				n++
			}
		}
		if m.Lines() != n {
			t.Fatalf("lines = %d, want %d", m.Lines(), n)
		}
		for _, c := range m.Clusters() {
			if c.Count <= 0 || c.Tags["t"] != c.Count || !utf8.ValidString(c.Sample) && utf8.ValidString(in) {
				t.Fatalf("cluster %+v", c)
			}
		}
	})
}

func BenchmarkMiner(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	formats := []string{
		"2024-05-01T10:00:%02d.123Z INFO request id=%d path=/api/items/%d took=%dms status=200",
		"2024-05-01T10:00:%02d.456Z ERROR dial tcp 10.0.%d.%d:5432: connect: connection refused (attempt %d)",
		`{"level":"warn","ts":17145576%02d,"msg":"slow query","duration":"%dms","rows":%d,"table":"t%d"}`,
		"E0501 10:00:%02d.123456       1 reflector.go:%d] failed to watch *v1.Pod: %d errors (%d)",
	}
	lines := make([]string, 10_000)
	for i := range lines {
		lines[i] = fmt.Sprintf(formats[r.IntN(len(formats))], r.IntN(60), r.IntN(1000), r.IntN(1000), r.IntN(500))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m := New(Config{})
		for _, l := range lines {
			m.Add(l, time.Time{}, "")
		}
		if len(m.Clusters()) > 20 {
			b.Fatalf("templates did not converge: %d", len(m.Clusters()))
		}
	}
	b.ReportMetric(float64(b.N*len(lines))/b.Elapsed().Seconds(), "lines/s")
}
