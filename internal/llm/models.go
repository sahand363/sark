package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ModelInfo is what a provider's model list says about one model. Most
// fields are only filled by OpenRouter-style lists; nil means "not given".
type ModelInfo struct {
	ID         string   `json:"id"`
	Name       string   `json:"name,omitempty"`       // display name
	Input      *float64 `json:"input,omitempty"`      // USD per 1M input tokens
	Output     *float64 `json:"output,omitempty"`     // USD per 1M output tokens
	Cached     *float64 `json:"cached,omitempty"`     // USD per 1M cached input tokens
	Context    int      `json:"context,omitempty"`    // context window in tokens
	Modalities []string `json:"modalities,omitempty"` // input modalities (text, image, …)
	Tools      *bool    `json:"tools,omitempty"`      // supports tool calls
	Reasoning  *bool    `json:"reasoning,omitempty"`  // thinking / reasoning model
}

// ModelIDs returns the ids in order.
func ModelIDs(infos []ModelInfo) []string {
	ids := make([]string, 0, len(infos))
	for _, m := range infos {
		ids = append(ids, m.ID)
	}
	return ids
}

// ListModelsDetailed lists the provider's models with whatever metadata
// its /models endpoint gives (prices, context, modalities, parameters).
func ListModelsDetailed(ctx context.Context, p ProviderConfig) ([]ModelInfo, error) {
	if p.Kind == KindGemini {
		return listGeminiModels(ctx, p)
	}
	if p.Kind == KindOnline {
		if Online == nil || Online.Models == nil {
			return nil, errors.New("online-server models work only in sark desktop paired with the online panel")
		}
		return Online.Models(ctx, p)
	}
	var url string
	hdr := http.Header{}
	switch p.Kind {
	case KindAnthropic:
		url = p.base() + "/v1/models?limit=1000"
		hdr.Set("x-api-key", p.APIKey)
		hdr.Set("anthropic-version", "2023-06-01")
	default:
		url = p.base() + "/models"
		if p.APIKey != "" {
			hdr.Set("Authorization", "Bearer "+p.APIKey)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	r.Header = hdr
	cl, err := p.client()
	if err != nil {
		return nil, err
	}
	resp, err := cl.Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(body), 500))
	}
	infos, err := ParseModelList(body)
	if err != nil {
		return nil, err
	}
	if p.Kind == KindOpenAI {
		keep := map[string]bool{}
		for _, id := range filterChatModels(ModelIDs(infos)) {
			keep[id] = true
		}
		out := infos[:0]
		for _, m := range infos {
			if keep[m.ID] {
				out = append(out, m)
			}
		}
		infos = out
	}
	if p.Kind != KindAnthropic { // Anthropic already returns newest first
		sort.SliceStable(infos, func(i, j int) bool { return infos[i].ID < infos[j].ID })
	}
	return infos, nil
}

// flexNum reads a JSON number or a numeric string ("0.000003").
type flexNum struct {
	v  float64
	ok bool
}

func (f *flexNum) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil // unknown format: treat as not given
	}
	f.v, f.ok = v, true
	return nil
}

// perMillion turns a per-token price into USD per 1M tokens. Negative values
// (OpenRouter uses -1 for "varies", e.g. auto routers) count as unknown.
func perMillion(f flexNum) *float64 {
	if !f.ok || f.v < 0 {
		return nil
	}
	v := f.v * 1e6
	v = float64(int64(v*1e6+0.5)) / 1e6 // drop float noise (0.000003*1e6)
	return &v
}

// ParseModelList reads an OpenAI-style /models answer, including the extra
// fields OpenRouter (and compatible routers) add, Anthropic's display_name,
// and Ollama's native {"models":[{"name":…}]} shape.
func ParseModelList(body []byte) ([]ModelInfo, error) {
	var out struct {
		Data []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			DisplayName   string `json:"display_name"`
			ContextLength int    `json:"context_length"`
			Pricing       struct {
				Prompt     flexNum `json:"prompt"`
				Completion flexNum `json:"completion"`
				CacheRead  flexNum `json:"input_cache_read"`
			} `json:"pricing"`
			Architecture struct {
				InputModalities []string `json:"input_modalities"`
				Modality        string   `json:"modality"` // "text+image->text"
			} `json:"architecture"`
			TopProvider struct {
				ContextLength int `json:"context_length"`
			} `json:"top_provider"`
			SupportedParameters []string `json:"supported_parameters"`
		} `json:"data"`
		Models []struct { // Ollama native shape, just in case
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("unexpected response: %s", truncate(string(body), 300))
	}
	infos := make([]ModelInfo, 0, len(out.Data)+len(out.Models))
	for _, d := range out.Data {
		if d.ID == "" {
			continue
		}
		m := ModelInfo{ID: d.ID, Name: d.Name, Context: d.ContextLength}
		if m.Name == "" {
			m.Name = d.DisplayName
		}
		if m.Name == d.ID {
			m.Name = ""
		}
		if m.Context == 0 {
			m.Context = d.TopProvider.ContextLength
		}
		m.Input, m.Output, m.Cached = perMillion(d.Pricing.Prompt), perMillion(d.Pricing.Completion), perMillion(d.Pricing.CacheRead)
		m.Modalities = d.Architecture.InputModalities
		if len(m.Modalities) == 0 && d.Architecture.Modality != "" {
			in, _, _ := strings.Cut(d.Architecture.Modality, "->")
			m.Modalities = strings.Split(in, "+")
		}
		if d.SupportedParameters != nil {
			t := contains(d.SupportedParameters, "tools")
			r := contains(d.SupportedParameters, "reasoning") || contains(d.SupportedParameters, "include_reasoning")
			m.Tools, m.Reasoning = &t, &r
		}
		infos = append(infos, m)
	}
	for _, d := range out.Models {
		infos = append(infos, ModelInfo{ID: d.Name})
	}
	return infos, nil
}
