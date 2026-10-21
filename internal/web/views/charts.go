package views

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/a-h/templ"
)

func f1(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

// clip shortens s to at most n characters, ending with an ellipsis when it
// had to cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// Sparkline draws values as a small line with a filled area. class adds a
// color: ok, bad or ai.
func Sparkline(values []float64, w, h int, class string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, out io.Writer) error {
		finite := make([]float64, 0, len(values))
		for _, v := range values {
			if !math.IsNaN(v) && !math.IsInf(v, 0) {
				finite = append(finite, v)
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, `<svg class="%s" width="%d" height="%d" viewBox="0 0 %d %d" aria-hidden="true">`,
			templ.EscapeString(joinClass("chart", class)), w, h, w, h)
		if len(finite) >= 2 {
			lo, hi := slices.Min(finite), slices.Max(finite)
			if hi == lo {
				hi = lo + 1
			}
			step := float64(w-2) / float64(len(finite)-1)
			pts := make([]string, len(finite))
			for i, v := range finite {
				x := 1 + float64(i)*step
				y := float64(h-2) - (v-lo)/(hi-lo)*float64(h-4)
				pts[i] = f1(x) + "," + f1(y)
			}
			line := strings.Join(pts, " ")
			fmt.Fprintf(&b, `<polygon class="area" points="1,%d %s %s,%d"/>`, h, line, f1(1+float64(len(finite)-1)*step), h)
			fmt.Fprintf(&b, `<polyline class="line" points="%s"/>`, line)
		} else {
			fmt.Fprintf(&b, `<line class="grid-line" x1="0" y1="%d" x2="%d" y2="%d"/>`, h/2, w, h/2)
		}
		b.WriteString(`</svg>`)
		_, err := io.WriteString(out, b.String())
		return err
	})
}

// Gauge draws a ring gauge for a fraction (0..1) with a value and caption
// in the middle. Over 80% turns amber, over 95% red.
func Gauge(frac float64, value, caption string, size int) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, out io.Writer) error {
		if math.IsNaN(frac) {
			frac = 0
		}
		frac = math.Max(0, math.Min(1, frac))
		cls := "gauge"
		switch {
		case frac >= 0.95:
			cls += " bad"
		case frac >= 0.8:
			cls += " warn"
		}
		r := float64(size)/2 - 6
		c := 2 * math.Pi * r
		// A 270° arc, starting bottom-left.
		arc := c * 0.75
		mid := float64(size) / 2
		var b strings.Builder
		fmt.Fprintf(&b, `<svg class="%s" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s">`, cls, size, size, size, size, templ.EscapeString(caption+" "+value))
		fmt.Fprintf(&b, `<g transform="rotate(135 %s %s)">`, f1(mid), f1(mid))
		fmt.Fprintf(&b, `<circle class="track" cx="%s" cy="%s" r="%s" stroke-width="7" stroke-dasharray="%s %s"/>`, f1(mid), f1(mid), f1(r), f1(arc), f1(c))
		if frac > 0 {
			fmt.Fprintf(&b, `<circle class="fill" cx="%s" cy="%s" r="%s" stroke-width="7" stroke-dasharray="%s %s"/>`, f1(mid), f1(mid), f1(r), f1(arc*frac), f1(c))
		}
		b.WriteString(`</g>`)
		fmt.Fprintf(&b, `<text class="val" x="%s" y="%s" text-anchor="middle">%s</text>`, f1(mid), f1(mid+3), templ.EscapeString(value))
		fmt.Fprintf(&b, `<text class="cap" x="%s" y="%s" text-anchor="middle">%s</text>`, f1(mid), f1(mid+17), templ.EscapeString(caption))
		b.WriteString(`</svg>`)
		_, err := io.WriteString(out, b.String())
		return err
	})
}

// Segment is one slice of a donut.
type Segment struct {
	Value float64
	Class string // seg-ok, seg-warn, seg-bad, seg-info, seg-ai
}

// Donut draws proportions as a ring with a label in the middle.
func Donut(segs []Segment, size int, center, caption string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, out io.Writer) error {
		total := 0.0
		for _, s := range segs {
			total += math.Max(s.Value, 0)
		}
		r := float64(size)/2 - 7
		c := 2 * math.Pi * r
		mid := f1(float64(size) / 2)
		var b strings.Builder
		fmt.Fprintf(&b, `<svg class="donut" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s">`, size, size, size, size, templ.EscapeString(caption))
		fmt.Fprintf(&b, `<circle class="seg-idle" cx="%s" cy="%s" r="%s" fill="none" stroke-width="9"/>`, mid, mid, f1(r))
		if total > 0 {
			offset := 0.0
			for _, s := range segs {
				if s.Value <= 0 {
					continue
				}
				l := c * s.Value / total
				gap := math.Min(2, l/3)
				fmt.Fprintf(&b, `<circle class="%s" cx="%s" cy="%s" r="%s" fill="none" stroke-width="9" stroke-dasharray="%s %s" stroke-dashoffset="%s" transform="rotate(-90 %s %s)"/>`,
					templ.EscapeString(s.Class), mid, mid, f1(r), f1(l-gap), f1(c-l+gap), f1(-offset), mid, mid)
				offset += l
			}
		}
		fmt.Fprintf(&b, `<text x="%s" y="%s" text-anchor="middle" class="gauge"><tspan class="val">%s</tspan></text>`, mid, f1(float64(size)/2+5), templ.EscapeString(center))
		b.WriteString(`</svg>`)
		_, err := io.WriteString(out, b.String())
		return err
	})
}

// DAGNode is one node of a dependency graph.
type DAGNode struct {
	ID, Label, Sub string
	Status         string // ok, bad, warn, pending, idle
	Deps           []string
	Href           string
}

// DAG lays nodes out in layers by dependency depth (dependencies on the
// left) and draws edges as curves.
func DAG(nodes []DAGNode) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, out io.Writer) error {
		byID := make(map[string]*DAGNode, len(nodes))
		for i := range nodes {
			byID[nodes[i].ID] = &nodes[i]
		}
		depth := map[string]int{}
		var visit func(id string, seen map[string]bool) int
		visit = func(id string, seen map[string]bool) int {
			if d, ok := depth[id]; ok {
				return d
			}
			if seen[id] {
				return 0
			}
			seen[id] = true
			d := 0
			if n := byID[id]; n != nil {
				for _, dep := range n.Deps {
					if _, ok := byID[dep]; ok {
						d = max(d, visit(dep, seen)+1)
					}
				}
			}
			depth[id] = d
			return d
		}
		layers := [][]string{}
		for i := range nodes {
			d := visit(nodes[i].ID, map[string]bool{})
			for len(layers) <= d {
				layers = append(layers, nil)
			}
			layers[d] = append(layers[d], nodes[i].ID)
		}
		for _, l := range layers {
			slices.Sort(l)
		}
		const nodeW, nodeH, colGap, rowGap, pad = 168, 44, 64, 14, 8
		rows := 0
		for _, l := range layers {
			rows = max(rows, len(l))
		}
		width := pad*2 + len(layers)*nodeW + max(len(layers)-1, 0)*colGap
		height := pad*2 + rows*nodeH + max(rows-1, 0)*rowGap
		pos := map[string][2]int{}
		for col, l := range layers {
			offset := (rows - len(l)) * (nodeH + rowGap) / 2
			for row, id := range l {
				pos[id] = [2]int{pad + col*(nodeW+colGap), pad + offset + row*(nodeH+rowGap)}
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, `<svg class="dag" viewBox="0 0 %d %d" width="%d" role="img" aria-label="module dependency graph">`, width, max(height, 60), width)
		for i := range nodes {
			to := pos[nodes[i].ID]
			for _, dep := range nodes[i].Deps {
				from, ok := pos[dep]
				if !ok {
					continue
				}
				x1, y1 := from[0]+nodeW, from[1]+nodeH/2
				x2, y2 := to[0], to[1]+nodeH/2
				mx := (x1 + x2) / 2
				fmt.Fprintf(&b, `<path class="edge" d="M%d %d C%d %d %d %d %d %d"/>`, x1, y1, mx, y1, mx, y2, x2, y2)
			}
		}
		for i := range nodes {
			n := &nodes[i]
			p := pos[n.ID]
			st := n.Status
			if st == "" {
				st = "idle"
			}
			if n.Href != "" {
				fmt.Fprintf(&b, `<a href="%s">`, templ.EscapeString(n.Href))
			}
			title := n.Label
			if n.Sub != "" {
				title += " · " + n.Sub
			}
			fmt.Fprintf(&b, `<g class="node %s"><title>%s</title><rect x="%d" y="%d" width="%d" height="%d" rx="8"/>`, templ.EscapeString(st), templ.EscapeString(title), p[0], p[1], nodeW, nodeH)
			fmt.Fprintf(&b, `<circle class="%s" cx="%d" cy="%d" r="4"/>`, templ.EscapeString(st), p[0]+14, p[1]+nodeH/2)
			fmt.Fprintf(&b, `<text x="%d" y="%d">%s</text>`, p[0]+26, p[1]+19, templ.EscapeString(clip(n.Label, 22)))
			if n.Sub != "" {
				fmt.Fprintf(&b, `<text class="sub" x="%d" y="%d">%s</text>`, p[0]+26, p[1]+34, templ.EscapeString(clip(n.Sub, 27)))
			}
			b.WriteString(`</g>`)
			if n.Href != "" {
				b.WriteString(`</a>`)
			}
		}
		b.WriteString(`</svg>`)
		_, err := io.WriteString(out, b.String())
		return err
	})
}

// Blip is a problem on the overview radar.
type Blip struct {
	ID       string
	Severity string // critical, warning, info
}

// Radar draws active problems as blips on a sweeping radar: critical ones
// near the center, positioned by a hash of their ID so they stay put.
func Radar(blips []Blip, size int) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, out io.Writer) error {
		c := float64(size) / 2
		r := c - 2
		var b strings.Builder
		fmt.Fprintf(&b, `<svg class="radar-svg" width="%d" height="%d" viewBox="0 0 %d %d" aria-hidden="true">`, size, size, size, size)
		for _, f := range []float64{1, 0.66, 0.33} {
			fmt.Fprintf(&b, `<circle class="ring" cx="%s" cy="%s" r="%s"/>`, f1(c), f1(c), f1(r*f))
		}
		fmt.Fprintf(&b, `<line class="ring" x1="%s" y1="0" x2="%s" y2="%d"/><line class="ring" x1="0" y1="%s" x2="%d" y2="%s"/>`, f1(c), f1(c), size, f1(c), size, f1(c))
		fmt.Fprintf(&b, `<g class="sweep"><path d="M%s %s L%s %s A%s %s 0 0 1 %s %s Z"/></g>`,
			f1(c), f1(c), f1(c), f1(c-r), f1(r), f1(r), f1(c+r*math.Sin(math.Pi/4)), f1(c-r*math.Cos(math.Pi/4)))
		for i, bl := range blips {
			if i >= 24 {
				break
			}
			h := 0
			for _, ch := range bl.ID {
				h = h*31 + int(ch)
			}
			angle := float64(h%360) * math.Pi / 180
			dist := 0.78
			switch bl.Severity {
			case "critical":
				dist = 0.3 + float64(h%15)/100
			case "warning":
				dist = 0.55 + float64(h%15)/100
			}
			x, y := c+r*dist*math.Cos(angle), c+r*dist*math.Sin(angle)
			fmt.Fprintf(&b, `<circle class="blip %s" cx="%s" cy="%s" r="3.5"/>`, templ.EscapeString(bl.Severity), f1(x), f1(y))
		}
		b.WriteString(`<circle class="center" cx="` + f1(c) + `" cy="` + f1(c) + `" r="2.5"/></svg>`)
		_, err := io.WriteString(out, b.String())
		return err
	})
}
