package web

import (
	"regexp"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v3"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/web/views"
)

var (
	yamlLineRE     = regexp.MustCompile(`line (\d+)`)
	unknownFieldRE = regexp.MustCompile(`unknown field "([^"]+)"`)
	goFieldRE      = regexp.MustCompile(`Go struct field [A-Za-z]*\.([\w.]+) of type`)
	fieldPathRE    = regexp.MustCompile(`^([A-Za-z][\w-]*(?:\.[\w./-]+)*): `)
	quotedRE       = regexp.MustCompile(`"([^"]{2,})"`)
)

// validationErrors turns a parse or validation error into one entry per
// problem, with the line it refers to when it can be found: YAML syntax
// errors carry it, unknown fields and field paths are looked up in the
// document.
func validationErrors(content string, err error) []views.ValidationError {
	var root yaml.Node
	parsed := yaml.Unmarshal([]byte(content), &root) == nil
	var out []views.ValidationError
	for raw := range strings.SplitSeq(err.Error(), "\n") {
		msg := strings.TrimSpace(raw)
		if msg == "" || strings.HasSuffix(msg, "invalid configuration:") {
			continue
		}
		msg = strings.TrimPrefix(msg, "parsing: ")
		msg = strings.TrimPrefix(msg, "error converting YAML to JSON: ")
		msg = strings.TrimPrefix(msg, "error unmarshaling JSON: while decoding JSON: ")
		e := views.ValidationError{Message: msg}
		switch {
		case yamlLineRE.MatchString(msg) && strings.Contains(msg, "yaml:"):
			e.Line, _ = strconv.Atoi(yamlLineRE.FindStringSubmatch(msg)[1])
		case unknownFieldRE.MatchString(msg):
			e.Line = lineOfKey(content, unknownFieldRE.FindStringSubmatch(msg)[1])
		case goFieldRE.MatchString(msg) && parsed:
			e.Line = lineOfPath(&root, strings.Split(goFieldRE.FindStringSubmatch(msg)[1], "."))
		case fieldPathRE.MatchString(msg) && parsed:
			e.Line = lineOfPath(&root, strings.Split(fieldPathRE.FindStringSubmatch(msg)[1], "."))
		}
		if e.Line == 0 {
			// Unknown names ("unknown profile \"x\"") point at their first use.
			for _, m := range quotedRE.FindAllStringSubmatch(msg, -1) {
				if l := lineOfText(content, m[1]); l > 0 {
					e.Line = l
					break
				}
			}
		}
		out = append(out, e)
	}
	return out
}

// lineOfPath finds the line of a dotted path (spec.nodes.workers) in a
// document; it stops at the deepest key that exists.
func lineOfPath(root *yaml.Node, path []string) int {
	n := root
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	line := 0
	for i := 0; i < len(path); i++ {
		if n.Kind != yaml.MappingNode {
			break
		}
		found := false
		// Map keys may themselves contain dots (module names do not, but
		// a provider named "a.b" would): try the longest key first.
		for j := len(path); j > i && !found; j-- {
			key := strings.Join(path[i:j], ".")
			for k := 0; k+1 < len(n.Content); k += 2 {
				if n.Content[k].Value == key {
					line, n, found = n.Content[k].Line, n.Content[k+1], true
					i = j - 1
					break
				}
			}
		}
		if !found {
			break
		}
	}
	return line
}

// lineOfKey finds the first line defining key.
func lineOfKey(content, key string) int {
	for i, l := range strings.Split(content, "\n") {
		t := strings.TrimLeft(l, " -")
		if strings.HasPrefix(t, key+":") || strings.HasPrefix(t, `"`+key+`":`) {
			return i + 1
		}
	}
	return 0
}

func lineOfText(content, text string) int {
	for i, l := range strings.Split(content, "\n") {
		if strings.Contains(l, text) {
			return i + 1
		}
	}
	return 0
}
