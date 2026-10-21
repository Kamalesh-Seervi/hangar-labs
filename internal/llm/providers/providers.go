// Package providers builds llm.Providers from hangar's configuration.
package providers

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/anthropic"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/copilot"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/gemini"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/openai"
)

// OllamaURL is where the Ollama app listens by default.
const OllamaURL = "http://127.0.0.1:11434/v1"

// SecretResolver resolves "env:"/"keychain:" references.
type SecretResolver interface {
	Resolve(ctx context.Context, ref string) (string, error)
}

// Resolve picks a provider: the named one, else the configured default,
// else the only one configured.
func Resolve(cfg config.AIConfig, name string) (string, config.ProviderConfig, error) {
	if name == "" {
		name = cfg.Default
	}
	if name == "" && len(cfg.Providers) == 1 {
		for n := range cfg.Providers {
			name = n
		}
	}
	if name == "" {
		if len(cfg.Providers) == 0 {
			return "", config.ProviderConfig{}, errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "no AI provider is configured"),
				"add one, e.g. 'hangar ai add ollama --type ollama --model llama3.2' or see 'hangar ai add --help'")
		}
		return "", config.ProviderConfig{}, errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "several AI providers are configured"),
			"choose one with --provider, or set a default with 'hangar ai default NAME'")
	}
	pc, ok := cfg.Providers[name]
	if !ok {
		names := make([]string, 0, len(cfg.Providers))
		for n := range cfg.Providers {
			names = append(names, n)
		}
		slices.Sort(names)
		return "", config.ProviderConfig{}, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "AI provider %q is not configured", name),
			"configured: "+joinOrNone(names))
	}
	return name, pc, nil
}

// New builds the provider called name.
func New(ctx context.Context, name string, pc config.ProviderConfig, secrets SecretResolver) (llm.Provider, error) {
	if pc.Model == "" {
		return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "ai.providers.%s.model is not set", name),
			"list the models with 'hangar ai models "+name+"' and set one with 'hangar ai add "+name+" --model ...'")
	}
	key, err := secrets.Resolve(ctx, pc.APIKeyRef)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: 5 * time.Minute}
	switch pc.Type {
	case config.ProviderOllama:
		base := pc.BaseURL
		if base == "" {
			base = OllamaURL
		}
		return openai.New(openai.Options{Name: name, BaseURL: base, APIKey: key, Model: pc.Model, Local: true, HTTPClient: hc, MaxRetries: 1}), nil
	case config.ProviderOpenAICompatible:
		if key == "" && !isLoopback(pc.BaseURL) {
			return nil, missingKey(name)
		}
		return openai.New(openai.Options{Name: name, BaseURL: pc.BaseURL, APIKey: key, Model: pc.Model, HTTPClient: hc, MaxRetries: 2}), nil
	case config.ProviderAnthropic:
		if key == "" && !isLoopback(pc.BaseURL) {
			return nil, missingKey(name)
		}
		return anthropic.New(anthropic.Options{Name: name, BaseURL: pc.BaseURL, APIKey: key, Model: pc.Model, HTTPClient: hc, MaxRetries: 2}), nil
	case config.ProviderGemini:
		o := gemini.Options{Name: name, BaseURL: pc.BaseURL, APIKey: key, Model: pc.Model, HTTPClient: hc, MaxRetries: 2}
		if v := pc.Vertex; v != nil {
			o.Vertex = &gemini.Vertex{Project: v.Project, Location: v.Location}
		} else if key == "" && !isLoopback(pc.BaseURL) {
			return nil, missingKey(name, "or use Vertex AI with your gcloud credentials: hangar ai add "+name+" --vertex-project PROJECT --vertex-location us-central1")
		}
		return gemini.New(o), nil
	default:
		return newOther(ctx, name, pc, key, hc)
	}
}

// missingKey reports a provider without an API key; more hints follow the
// main one.
func missingKey(name string, more ...string) error {
	err := errdefs.Newf(errdefs.KindFailedPrecondition, "AI provider %q has no API key", name)
	for i := len(more) - 1; i >= 0; i-- {
		err = errdefs.WithHint(err, more[i])
	}
	return errdefs.WithHint(err, "store one with 'hangar ai login "+name+"', or reference an environment variable with 'hangar ai add "+name+" --key-ref env:VAR'")
}

func isLoopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func joinOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

// newOther builds providers whose SDKs live in their own packages.
func newOther(_ context.Context, name string, pc config.ProviderConfig, _ string, _ *http.Client) (llm.Provider, error) {
	switch pc.Type {
	case config.ProviderCopilot:
		return copilot.New(copilot.Options{Name: name, Model: pc.Model})
	default:
		return nil, errdefs.Newf(errdefs.KindNotImplemented, "AI provider type %q (%s) is not available in this build", pc.Type, name)
	}
}
