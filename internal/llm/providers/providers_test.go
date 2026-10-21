package providers

import (
	"context"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/anthropic"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/gemini"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/openai"
)

type secrets map[string]string

func (s secrets) Resolve(_ context.Context, ref string) (string, error) { return s[ref], nil }

func TestNew(t *testing.T) {
	t.Parallel()
	keys := secrets{"env:KEY": "sk-1"}
	for _, tc := range []struct {
		name    string
		pc      config.ProviderConfig
		want    string // provider type, or an error kind
		local   bool
		wantErr errdefs.Kind
		hint    string
	}{
		{name: "ollama", pc: config.ProviderConfig{Type: config.ProviderOllama, Model: "llama3.2"}, want: "*openai.Provider", local: true},
		{name: "oai", pc: config.ProviderConfig{Type: config.ProviderOpenAICompatible, Model: "gpt", APIKeyRef: "env:KEY"}, want: "*openai.Provider"},
		{name: "litellm", pc: config.ProviderConfig{Type: config.ProviderOpenAICompatible, Model: "m", BaseURL: "http://localhost:4000"}, want: "*openai.Provider"},
		{name: "oai-nokey", pc: config.ProviderConfig{Type: config.ProviderOpenAICompatible, Model: "gpt"}, wantErr: errdefs.KindFailedPrecondition, hint: "hangar ai login oai-nokey"},
		{name: "claude", pc: config.ProviderConfig{Type: config.ProviderAnthropic, Model: "claude", APIKeyRef: "env:KEY"}, want: "*anthropic.Provider"},
		{name: "claude-nokey", pc: config.ProviderConfig{Type: config.ProviderAnthropic, Model: "claude"}, wantErr: errdefs.KindFailedPrecondition, hint: "--key-ref env:VAR"},
		{name: "gem", pc: config.ProviderConfig{Type: config.ProviderGemini, Model: "gemini-2.5-flash", APIKeyRef: "env:KEY"}, want: "*gemini.Provider"},
		{name: "gem-nokey", pc: config.ProviderConfig{Type: config.ProviderGemini, Model: "gemini-2.5-flash"}, wantErr: errdefs.KindFailedPrecondition, hint: "--vertex-project"},
		{name: "vertex", pc: config.ProviderConfig{Type: config.ProviderGemini, Model: "gemini-2.5-flash", Vertex: &config.VertexConfig{Project: "p", Location: "us-central1"}}, want: "*gemini.Provider"},
		{name: "nomodel", pc: config.ProviderConfig{Type: config.ProviderAnthropic}, wantErr: errdefs.KindFailedPrecondition, hint: "hangar ai models nomodel"},
	} {
		p, err := New(t.Context(), tc.name, tc.pc, keys)
		if tc.wantErr != errdefs.KindUnknown {
			if !errdefs.Is(err, tc.wantErr) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), tc.hint) {
				t.Errorf("%s: err = %v, hints %v", tc.name, err, errdefs.Hints(err))
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		var typ string
		switch p.(type) {
		case *openai.Provider:
			typ = "*openai.Provider"
		case *anthropic.Provider:
			typ = "*anthropic.Provider"
		case *gemini.Provider:
			typ = "*gemini.Provider"
		}
		if typ != tc.want || p.Local() != tc.local || p.Name() != tc.name || p.Model() != tc.pc.Model {
			t.Errorf("%s: got %T (local %v)", tc.name, p, p.Local())
		}
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	one := config.AIConfig{Providers: map[string]config.ProviderConfig{"a": {Type: config.ProviderOllama}}}
	if name, _, err := Resolve(one, ""); err != nil || name != "a" {
		t.Fatalf("only provider = %q, %v", name, err)
	}
	two := config.AIConfig{Providers: map[string]config.ProviderConfig{"a": {}, "b": {}}}
	if _, _, err := Resolve(two, ""); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("ambiguous = %v", err)
	}
	two.Default = "b"
	if name, _, err := Resolve(two, ""); err != nil || name != "b" {
		t.Fatalf("default = %q, %v", name, err)
	}
	if _, _, err := Resolve(two, "c"); !errdefs.IsNotFound(err) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "a, b") {
		t.Fatalf("missing = %v", err)
	}
	if _, _, err := Resolve(config.AIConfig{}, ""); !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("none = %v", err)
	}
}
