package bot

import (
	"sort"
	"strings"

	"github.com/magicwubiao/magic-bot/internal/llm"
)

// ResolveMedia picks the provider media client and model for a request kind
// ("stt", "tts" or "image"). model may be empty, a provider name, a provider
// model id, or "<provider>/<model>". It also returns the provider's default
// TTS voice (empty for other kinds).
func (m *Manager) ResolveMedia(kind, model string) (llm.MediaClient, string, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.providers))
	for n := range m.providers {
		names = append(names, n)
	}
	sort.Strings(names)

	model = strings.TrimSpace(model)
	prov, modelID := "", model
	if p, suffix, ok := strings.Cut(model, "/"); ok {
		if _, exists := m.providers[p]; exists {
			prov, modelID = p, strings.TrimSpace(suffix)
		}
	}
	configured := func(p ProviderInfo) (string, string) {
		switch kind {
		case "stt":
			return p.STTModel, ""
		case "tts":
			return p.TTSModel, p.TTSVoice
		case "image":
			return p.ImageModel, ""
		}
		return "", ""
	}
	hasMedia := func(p ProviderInfo) bool {
		_, ok := p.Client.(llm.MediaClient)
		return ok
	}
	// Match a provider whose configured model equals the requested model.
	if prov == "" && modelID != "" {
		for _, n := range names {
			p := m.providers[n]
			cm, _ := configured(p)
			if cm != "" && cm == modelID && hasMedia(p) {
				prov = n
				break
			}
		}
	}
	// Otherwise use the first provider configured (and capable) for the kind.
	if prov == "" {
		for _, n := range names {
			p := m.providers[n]
			cm, _ := configured(p)
			if cm != "" && hasMedia(p) {
				prov = n
				break
			}
		}
	}
	// Last resort: any provider whose client supports media calls, allowing
	// arbitrary caller-supplied model names.
	if prov == "" {
		for _, n := range names {
			if hasMedia(m.providers[n]) {
				prov = n
				break
			}
		}
	}
	if prov == "" {
		return nil, "", "", false
	}
	p := m.providers[prov]
	mc, ok := p.Client.(llm.MediaClient)
	if !ok {
		return nil, "", "", false
	}
	cm, voice := configured(p)
	if modelID == "" || modelID == prov {
		modelID = cm
	}
	return mc, modelID, voice, true
}

// EmbedModel resolves an embedding request model to a client and concrete
// model id. It accepts a provider name, a configured embedding model,
// "<provider>/<model>", or any model id when a provider has embeddings.
func (m *Manager) EmbedModel(name string) (llm.Embedder, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.providers))
	for n := range m.providers {
		names = append(names, n)
	}
	sort.Strings(names)
	name = strings.TrimSpace(name)
	embedderOf := func(p ProviderInfo) (llm.Embedder, bool) {
		e, ok := p.Client.(llm.Embedder)
		return e, ok
	}
	if prov, suffix, ok := strings.Cut(name, "/"); ok {
		if p, exists := m.providers[prov]; exists {
			if e, ok := embedderOf(p); ok {
				modelID := strings.TrimSpace(suffix)
				if modelID == "" {
					modelID = p.EmbeddingModel
				}
				if modelID != "" {
					return e, modelID, true
				}
			}
		}
	}
	if p, exists := m.providers[name]; exists && name != "" {
		if e, ok := embedderOf(p); ok && p.EmbeddingModel != "" {
			return e, p.EmbeddingModel, true
		}
	}
	if name != "" {
		for _, n := range names {
			p := m.providers[n]
			if p.EmbeddingModel == name {
				if e, ok := embedderOf(p); ok {
					return e, name, true
				}
			}
		}
	}
	for _, n := range names {
		p := m.providers[n]
		e, ok := embedderOf(p)
		if !ok {
			continue
		}
		modelID := name
		if modelID == "" {
			modelID = p.EmbeddingModel
		}
		if modelID != "" {
			return e, modelID, true
		}
	}
	return nil, "", false
}
