package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
)

// Report is a root-cause analysis. Evidence claims cite the tool calls that
// support them; hangar validates the citations.
type Report struct {
	Summary     string        `json:"summary"`
	RootCause   string        `json:"root_cause"`
	Confidence  string        `json:"confidence"`
	Impact      string        `json:"impact"`
	Evidence    []Evidence    `json:"evidence"`
	Remediation []Remediation `json:"remediation"`
	Prevention  []string      `json:"prevention"`
	Validation  *Validation   `json:"validation,omitempty"`
}

// Evidence is one claim and its sources.
type Evidence struct {
	Claim       string   `json:"claim"`
	ToolCallIDs []string `json:"tool_call_ids"`
}

// Remediation is one way to fix the problem.
type Remediation struct {
	Title      string `json:"title"`
	Risk       string `json:"risk"`
	Steps      string `json:"steps"`
	ApprovalID string `json:"approval_id,omitempty"`
}

// Validation is hangar's check of a report's citations.
type Validation struct {
	Cited       int      `json:"cited"`
	Uncited     []string `json:"uncited,omitempty"`
	UnknownRefs []string `json:"unknownRefs,omitempty"`
	// Downgraded is set when weak evidence lowered the stated confidence.
	Downgraded bool `json:"downgraded,omitempty"`
}

// Confidence levels.
const (
	ConfidenceHigh   = "high"
	ConfidenceMedium = "medium"
	ConfidenceLow    = "low"
)

func reportTool() llm.Tool {
	return llm.Tool{
		Name:        submitReport,
		Description: "Submit the final root-cause report. Call it once, when the investigation is complete.",
		Parameters: object([]string{"summary", "root_cause", "confidence", "evidence", "remediation"}, map[string]any{
			"summary":    strProp("Two or three sentences: what is broken, why, and the recommended fix."),
			"root_cause": strProp("The underlying cause, not the symptom."),
			"confidence": map[string]any{"type": "string", "enum": []string{ConfidenceHigh, ConfidenceMedium, ConfidenceLow}},
			"impact":     strProp("What is affected: workloads, endpoints, users."),
			"evidence": map[string]any{"type": "array", "items": object([]string{"claim", "tool_call_ids"}, map[string]any{
				"claim":         strProp("A fact established during the investigation."),
				"tool_call_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "IDs of the tool calls showing it."},
			})},
			"remediation": map[string]any{"type": "array", "items": object([]string{"title", "risk", "steps"}, map[string]any{
				"title":       strProp("Short name of the fix."),
				"risk":        map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}},
				"steps":       strProp("Exact steps or the change to make."),
				"approval_id": strProp("ID of the proposed change awaiting approval, if a change tool was used."),
			})},
			"prevention": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Follow-ups that keep it from recurring."},
		}),
	}
}

func parseReport(raw json.RawMessage) (*Report, error) {
	var r Report
	if err := json.Unmarshal(llm.ArgumentsObject(raw), &r); err != nil {
		return nil, fmt.Errorf("not valid JSON for the report schema: %w", err)
	}
	if strings.TrimSpace(r.Summary) == "" || strings.TrimSpace(r.RootCause) == "" {
		return nil, errors.New("summary and root_cause are required")
	}
	switch r.Confidence {
	case ConfidenceHigh, ConfidenceMedium, ConfidenceLow:
	default:
		r.Confidence = ConfidenceLow
	}
	r.Validation = nil // computed by hangar, never taken from the model
	return &r, nil
}

// fallbackReport wraps a model's free-text conclusion when it would not
// produce a structured report.
func fallbackReport(text string) *Report {
	text = strings.TrimSpace(text)
	if text == "" {
		text = "The model ended the investigation without a conclusion."
	}
	return &Report{Summary: text, RootCause: "Not determined: the model did not submit a structured report.", Confidence: ConfidenceLow}
}

// Validate checks citations against the calls that actually ran. Claims
// without valid citations are listed; if most claims are unsupported the
// confidence is lowered, so a fluent but unfounded report cannot look
// certain.
func (r *Report) Validate(calls []ToolCallRecord) {
	ids := map[string]bool{}
	for _, c := range calls {
		ids[c.ID] = true
	}
	v := &Validation{}
	for _, e := range r.Evidence {
		valid := 0
		for _, id := range e.ToolCallIDs {
			if ids[id] {
				valid++
			} else if !slices.Contains(v.UnknownRefs, id) {
				v.UnknownRefs = append(v.UnknownRefs, id)
			}
		}
		if valid > 0 {
			v.Cited++
		} else {
			v.Uncited = append(v.Uncited, e.Claim)
		}
	}
	weak := len(r.Evidence) == 0 || len(v.Uncited)*2 > len(r.Evidence)
	if weak && r.Confidence != ConfidenceLow {
		r.Confidence, v.Downgraded = ConfidenceLow, true
	}
	r.Validation = v
}

// Markdown renders the report as a postmortem document.
func (r *Report) Markdown(p *aiops.Problem, model string, at time.Time) string {
	var b strings.Builder
	title := "Root-cause analysis"
	if p != nil {
		title = p.Title
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	if p != nil {
		fmt.Fprintf(&b, "- **Target:** %s\n- **Severity:** %s\n- **First seen:** %s\n", p.Target, p.Severity, p.FirstSeen.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(&b, "- **Analyzed:** %s by %s\n- **Confidence:** %s\n\n", at.UTC().Format(time.RFC3339), model, r.Confidence)
	fmt.Fprintf(&b, "## Summary\n\n%s\n\n## Root cause\n\n%s\n\n", r.Summary, r.RootCause)
	if r.Impact != "" {
		fmt.Fprintf(&b, "## Impact\n\n%s\n\n", r.Impact)
	}
	if len(r.Evidence) > 0 {
		b.WriteString("## Evidence\n\n")
		for _, e := range r.Evidence {
			fmt.Fprintf(&b, "- %s", e.Claim)
			if len(e.ToolCallIDs) > 0 {
				fmt.Fprintf(&b, " _(%s)_", strings.Join(e.ToolCallIDs, ", "))
			}
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	if len(r.Remediation) > 0 {
		b.WriteString("## Remediation\n\n")
		for i, m := range r.Remediation {
			fmt.Fprintf(&b, "%d. **%s** (risk: %s)", i+1, m.Title, m.Risk)
			if m.ApprovalID != "" {
				fmt.Fprintf(&b, " · approval `%s`", m.ApprovalID)
			}
			fmt.Fprintf(&b, "\n   %s\n", strings.ReplaceAll(strings.TrimSpace(m.Steps), "\n", "\n   "))
		}
		b.WriteByte('\n')
	}
	if len(r.Prevention) > 0 {
		b.WriteString("## Prevention\n\n")
		for _, x := range r.Prevention {
			fmt.Fprintf(&b, "- %s\n", x)
		}
		b.WriteByte('\n')
	}
	if v := r.Validation; v != nil && (len(v.Uncited) > 0 || len(v.UnknownRefs) > 0) {
		b.WriteString("## Evidence check\n\n")
		if len(v.Uncited) > 0 {
			fmt.Fprintf(&b, "%d claim(s) are not supported by a tool call.", len(v.Uncited))
		}
		if v.Downgraded {
			b.WriteString(" Confidence was lowered to low.")
		}
		b.WriteString("\n")
	}
	return b.String()
}
