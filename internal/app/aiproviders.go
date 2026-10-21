package app

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// ProviderInput describes a change to an AI provider. Unless Replace is set,
// empty fields keep their current value, as with `hangar ai add` flags.
type ProviderInput struct {
	Type           config.ProviderType
	BaseURL        string
	Model          string
	KeyRef         string
	VertexProject  string
	VertexLocation string
	// NoVertex switches a Gemini provider back from Vertex AI to the Gemini API.
	NoVertex    bool
	MakeDefault bool
	// Replace sets every field as given: empty values clear them.
	Replace bool
}

// ProviderChange reports what SaveProvider did.
type ProviderChange struct {
	Name     string
	Provider config.ProviderConfig
	Created  bool
	Default  bool
}

// ProviderTypeList names the provider types, for messages.
func ProviderTypeList() string {
	names := make([]string, 0, len(config.ProviderTypes))
	for _, t := range config.ProviderTypes {
		names = append(names, string(t))
	}
	return strings.Join(names, ", ")
}

// NeedsKey reports whether a provider authenticates with an API key.
func NeedsKey(p config.ProviderConfig) bool {
	switch p.Type {
	case config.ProviderOpenAICompatible, config.ProviderAnthropic:
		return true
	case config.ProviderGemini:
		return p.Vertex == nil
	case config.ProviderOllama, config.ProviderCopilot:
		return false
	}
	return false
}

// SaveProvider adds or updates an AI provider. The first provider becomes
// the default.
func (a *App) SaveProvider(name string, in ProviderInput) (ProviderChange, error) {
	if in.Type != "" && !slices.Contains(config.ProviderTypes, in.Type) {
		return ProviderChange{}, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "unknown provider type %q", in.Type), "types: "+ProviderTypeList())
	}
	if !config.ValidName(name) {
		return ProviderChange{}, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "invalid provider name %q", name),
			"use lowercase letters, digits and dashes, e.g. copilot or claude")
	}
	var out ProviderChange
	_, err := a.cfg.Update(func(c *config.Config) error {
		if c.AI.Providers == nil {
			c.AI.Providers = map[string]config.ProviderConfig{}
		}
		p, exists := c.AI.Providers[name]
		if in.Replace {
			p = config.ProviderConfig{Type: p.Type, Vertex: p.Vertex}
		}
		if in.Type != "" {
			p.Type = in.Type
		}
		if !exists && p.Type == "" {
			return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "a type is required for a new provider"), "types: "+ProviderTypeList())
		}
		setString(&p.BaseURL, in.BaseURL, in.Replace)
		setString(&p.Model, in.Model, in.Replace)
		setString(&p.APIKeyRef, in.KeyRef, in.Replace)
		switch {
		case in.NoVertex || (in.Replace && in.VertexProject == ""):
			p.Vertex = nil
		case in.VertexProject != "" || in.VertexLocation != "":
			v := config.VertexConfig{Location: "us-central1"}
			if p.Vertex != nil {
				v = *p.Vertex
			}
			if in.VertexProject != "" {
				v.Project = in.VertexProject
			}
			if in.VertexLocation != "" {
				v.Location = in.VertexLocation
			}
			p.Vertex = &v
		}
		c.AI.Providers[name] = p
		if in.MakeDefault || len(c.AI.Providers) == 1 {
			c.AI.Default = name
		}
		out = ProviderChange{Name: name, Provider: p, Created: !exists, Default: c.AI.Default == name}
		return nil
	})
	if err != nil {
		return ProviderChange{}, err
	}
	a.forgetModels(name)
	return out, nil
}

func setString(dst *string, v string, replace bool) {
	if v != "" || replace {
		*dst = strings.TrimSpace(v)
	}
}

// ProviderKeyEntry is the keychain entry holding a provider's API key.
func ProviderKeyEntry(name string) string { return "ai-" + name }

// ProviderLogin stores a provider's API key in the OS keychain and points
// the provider at it. It returns the reference stored in the config.
func (a *App) ProviderLogin(ctx context.Context, name, key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", errdefs.New(errdefs.KindInvalidArgument, "the key is empty")
	}
	if _, ok := a.Config().AI.Providers[name]; !ok {
		return "", errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "AI provider %q is not configured", name), "add it first")
	}
	entry := ProviderKeyEntry(name)
	if err := a.Secrets().Set(ctx, entry, key); err != nil {
		return "", err
	}
	ref := "keychain:" + entry
	if _, err := a.cfg.Update(func(c *config.Config) error {
		p, ok := c.AI.Providers[name]
		if !ok {
			return errdefs.Newf(errdefs.KindNotFound, "AI provider %q is not configured", name)
		}
		p.APIKeyRef = ref
		c.AI.Providers[name] = p
		return nil
	}); err != nil {
		return "", err
	}
	a.forgetModels(name)
	return ref, nil
}

// RemoveProvider deletes an AI provider and the keychain entry hangar
// created for it.
func (a *App) RemoveProvider(ctx context.Context, name string) error {
	var ref string
	if _, err := a.cfg.Update(func(c *config.Config) error {
		p, ok := c.AI.Providers[name]
		if !ok {
			return errdefs.Newf(errdefs.KindNotFound, "AI provider %q is not configured", name)
		}
		ref = p.APIKeyRef
		delete(c.AI.Providers, name)
		if c.AI.Default == name {
			c.AI.Default = ""
		}
		return nil
	}); err != nil {
		return err
	}
	a.forgetModels(name)
	if entry, ok := strings.CutPrefix(ref, "keychain:"); ok {
		if err := a.Secrets().Delete(ctx, entry); err != nil {
			a.Log.Warn("could not remove the keychain entry", "entry", entry, "err", err)
		}
	}
	return nil
}

// SetDefaultProvider makes name the default AI provider.
func (a *App) SetDefaultProvider(name string) error {
	_, err := a.cfg.Update(func(c *config.Config) error {
		if _, ok := c.AI.Providers[name]; !ok {
			return errdefs.Newf(errdefs.KindNotFound, "AI provider %q is not configured", name)
		}
		c.AI.Default = name
		return nil
	})
	return err
}

// SecretStatus reports whether a secret reference resolves, never its value.
func (a *App) SecretStatus(ctx context.Context, ref string) bool {
	if ref == "" {
		return false
	}
	v, err := a.Secrets().Resolve(ctx, ref)
	return err == nil && v != ""
}

// modelsTTL is how long a provider's model list is reused.
const modelsTTL = 5 * time.Minute

type modelsEntry struct {
	models []string
	at     time.Time
	cfg    config.ProviderConfig
}

// ProviderModels lists the models a provider offers, sorted. Lists are
// reused for a few minutes; refresh forces a new request.
func (a *App) ProviderModels(ctx context.Context, name string, refresh bool) ([]string, error) {
	if name == "" {
		name = a.Config().AI.Default
	}
	pc, ok := a.Config().AI.Providers[name]
	a.modelsMu.Lock()
	e, hit := a.models[name]
	a.modelsMu.Unlock()
	if ok && hit && !refresh && time.Since(e.at) < modelsTTL && sameProvider(e.cfg, pc) {
		return slices.Clone(e.models), nil
	}
	p, err := a.Provider(ctx, name, true)
	if err != nil {
		return nil, err
	}
	models, err := p.Models(ctx)
	if err != nil {
		return nil, err
	}
	models = slices.Compact(slices.Sorted(slices.Values(models)))
	a.modelsMu.Lock()
	if a.models == nil {
		a.models = map[string]modelsEntry{}
	}
	a.models[name] = modelsEntry{models: models, at: time.Now(), cfg: pc}
	a.modelsMu.Unlock()
	return slices.Clone(models), nil
}

func sameProvider(x, y config.ProviderConfig) bool {
	return x.Type == y.Type && x.BaseURL == y.BaseURL && x.APIKeyRef == y.APIKeyRef &&
		(x.Vertex == nil) == (y.Vertex == nil) && (x.Vertex == nil || *x.Vertex == *y.Vertex)
}

func (a *App) forgetModels(name string) {
	a.modelsMu.Lock()
	defer a.modelsMu.Unlock()
	delete(a.models, name)
}
