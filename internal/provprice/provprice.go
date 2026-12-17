// Package provprice reads a provider's own published price list (for
// example AiPrime's public /public/models) and caches it.
package provprice

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sahand363/sark/internal/llm"
)

// Pair is a per-1M-token price pair (input/output, optional cached input).
type Pair struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
	Cached float64 `json:"cached,omitempty"`
}

// Model is what a price list says about one model. Nil pointers mean "not given".
type Model struct {
	ID           string   `json:"id"`
	Name         string   `json:"name,omitempty"`
	Context      int      `json:"context,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	Rank         int      `json:"rank,omitempty"` // 1 = most popular; 0 = not given
	Pinned       bool     `json:"pinned,omitempty"`
	USD          *Pair    `json:"usd,omitempty"`        // normal price, USD per 1M
	Toman        *Pair    `json:"toman,omitempty"`      // the shop's own Toman price per 1M
	PeakUSD      *Pair    `json:"peak_usd,omitempty"`   // busy-hour maximum, USD per 1M
	PeakToman    *Pair    `json:"peak_toman,omitempty"` // busy-hour maximum, Toman per 1M
	Tools        *bool    `json:"tools,omitempty"`
	Reasoning    *bool    `json:"reasoning,omitempty"`
	Vision       *bool    `json:"vision,omitempty"`
}

// List is a parsed price list.
type List struct {
	URL     string           `json:"url"`
	FX      float64          `json:"fx_toman_per_usd,omitempty"` // the shop's own rate
	Updated string           `json:"updated_at,omitempty"`
	Shape   string           `json:"shape"` // "aiprime" or "openrouter"
	Models  map[string]Model `json:"-"`
	Fetched time.Time        `json:"fetched"`
}

// Get returns one model's entry.
func (l *List) Get(id string) (Model, bool) {
	if l == nil {
		return Model{}, false
	}
	m, ok := l.Models[id]
	return m, ok
}

type rawPair struct {
	Input       *float64 `json:"input"`
	Output      *float64 `json:"output"`
	CachedInput *float64 `json:"cached_input"`
	Cached      *float64 `json:"cached"`
}

func (r *rawPair) pair() *Pair {
	if r == nil || r.Input == nil || r.Output == nil || *r.Input < 0 || *r.Output < 0 {
		return nil
	}
	p := &Pair{Input: *r.Input, Output: *r.Output}
	if r.CachedInput != nil {
		p.Cached = *r.CachedInput
	} else if r.Cached != nil {
		p.Cached = *r.Cached
	}
	return p
}

// Parse reads an AiPrime-style list ({"fx_toman_per_usd", "data":[{usd_per_1m,
// toman_per_1m, busy_max_*, context_window, capabilities, rank, pinned}]})
// or an OpenRouter-style /models list (per-token "pricing").
func Parse(body []byte) (*List, error) {
	var doc struct {
		FX      float64           `json:"fx_toman_per_usd"`
		Updated string            `json:"updated_at"`
		Data    []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errors.New("price list is not JSON")
	}
	l := &List{FX: doc.FX, Updated: doc.Updated, Models: map[string]Model{}}
	aiprime := false
	for _, raw := range doc.Data {
		var d struct {
			ID            string   `json:"id"`
			Name          string   `json:"name"`
			ContextWindow int      `json:"context_window"`
			Capabilities  []string `json:"capabilities"`
			Rank          int      `json:"rank"`
			Pinned        bool     `json:"pinned"`
			USD           *rawPair `json:"usd_per_1m"`
			Toman         *rawPair `json:"toman_per_1m"`
			PeakUSD       *rawPair `json:"busy_max_usd_per_1m"`
			PeakToman     *rawPair `json:"busy_max_toman_per_1m"`
		}
		if json.Unmarshal(raw, &d) != nil || d.ID == "" || d.USD == nil {
			continue
		}
		aiprime = true
		m := Model{ID: d.ID, Name: d.Name, Context: d.ContextWindow, Capabilities: d.Capabilities, Rank: d.Rank, Pinned: d.Pinned,
			USD: d.USD.pair(), Toman: d.Toman.pair(), PeakUSD: d.PeakUSD.pair(), PeakToman: d.PeakToman.pair()}
		if m.Name == m.ID {
			m.Name = ""
		}
		if d.Capabilities != nil {
			r, v := has(d.Capabilities, "reasoning", "thinking"), has(d.Capabilities, "vision", "image")
			m.Reasoning, m.Vision = &r, &v
			if has(d.Capabilities, "tools", "tool_calls", "function_calling") {
				t := true
				m.Tools = &t
			}
		}
		l.Models[d.ID] = m
	}
	l.Shape = "aiprime"
	if !aiprime { // OpenRouter-style
		l.Shape = "openrouter"
		infos, err := llm.ParseModelList(body)
		if err != nil {
			return nil, err
		}
		for _, in := range infos {
			if in.Input == nil || in.Output == nil {
				continue
			}
			m := Model{ID: in.ID, Name: in.Name, Context: in.Context, Rank: 0, Tools: in.Tools, Reasoning: in.Reasoning,
				USD: &Pair{Input: *in.Input, Output: *in.Output}}
			if in.Cached != nil {
				m.USD.Cached = *in.Cached
			}
			if len(in.Modalities) > 0 {
				v := has(in.Modalities, "image")
				m.Vision = &v
			}
			l.Models[in.ID] = m
		}
	}
	if len(l.Models) == 0 {
		return nil, errors.New("price list has no priced models")
	}
	return l, nil
}

func has(list []string, words ...string) bool {
	for _, s := range list {
		for _, w := range words {
			if strings.EqualFold(s, w) {
				return true
			}
		}
	}
	return false
}

// AutoURL is the price list used when the provider has none set: AiPrime's
// public list for api.aiprime.shop. Empty when nothing is known.
func AutoURL(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if h == "aiprime.shop" || strings.HasSuffix(h, ".aiprime.shop") {
		return "https://" + u.Host + "/public/models"
	}
	return ""
}

// ProbeURL is the {origin}/public/models address tried for other
// OpenAI-compatible providers (accepted only when it answers in the
// AiPrime shape).
func ProbeURL(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/public/models"
}

// Cache keeps fetched lists for TTL (failures for a few minutes).
type Cache struct {
	Get func(ctx context.Context, url string) ([]byte, error)
	TTL time.Duration

	mu   sync.Mutex
	ents map[string]*entry
}

type entry struct {
	l    *List
	err  error
	at   time.Time
	busy chan struct{}
}

// Lookup returns the list at url, fetching it when missing or older than
// TTL (1h by default). fresh forces a fetch. A failed fetch keeps serving
// the previous list when there is one.
func (c *Cache) Lookup(ctx context.Context, url string, fresh bool) (*List, error) {
	if url == "" {
		return nil, errors.New("no pricing URL")
	}
	ttl := c.TTL
	if ttl == 0 {
		ttl = time.Hour
	}
	c.mu.Lock()
	if c.ents == nil {
		c.ents = map[string]*entry{}
	}
	e := c.ents[url]
	if e != nil && e.busy != nil {
		ch := e.busy
		c.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		c.mu.Lock()
		e = c.ents[url]
	}
	if e != nil && !fresh {
		age := time.Since(e.at)
		if (e.err == nil && age < ttl) || (e.err != nil && age < 5*time.Minute) {
			l, err := e.l, e.err
			c.mu.Unlock()
			return l, err
		}
	}
	ch := make(chan struct{})
	prev := e
	c.ents[url] = &entry{busy: ch, at: time.Now()}
	if prev != nil {
		c.ents[url].l = prev.l
	}
	c.mu.Unlock()

	body, err := c.Get(ctx, url)
	var l *List
	if err == nil {
		l, err = Parse(body)
	}
	c.mu.Lock()
	ne := &entry{l: l, err: err, at: time.Now()}
	if l != nil {
		l.URL, l.Fetched = url, ne.at
	}
	if err != nil && prev != nil && prev.l != nil { // keep the last good list
		ne.l, ne.err = prev.l, nil
		ne.at = time.Now().Add(-ttl + 5*time.Minute) // retry in 5 minutes
	}
	c.ents[url] = ne
	close(ch)
	l, err = ne.l, ne.err
	c.mu.Unlock()
	return l, err
}
