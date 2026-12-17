package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/provprice"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/webtool"
)

// Price sources, as shown in the model table.
const (
	PriceManual   = "manual"   // M: an exact pricing entry the user added or edited
	PriceURL      = "url"      // P: the provider's own published price list
	PriceProvider = "provider" // P: prices in the provider's /models answer
	PriceTable    = "table"    // T: pricing-table prefix match
)

// priceCache returns the shared cache of provider price lists. Downloads
// follow the exit-proxy rules like web_fetch and the Toman rate.
func (a *Agent) priceCache() *provprice.Cache {
	a.pricesOnce.Do(func() {
		a.prices = &provprice.Cache{Get: func(ctx context.Context, url string) ([]byte, error) {
			if set, err := a.st.GetSettings(); err == nil {
				ctx = webtool.WithRoute(ctx, a.ExitProxyConfig(set), "")
			}
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			res, err := webtool.Fetch(ctx, url, true)
			if err != nil {
				return nil, err
			}
			if res.Status/100 != 2 {
				return nil, fmt.Errorf("HTTP %d", res.Status)
			}
			return []byte(res.Text), nil
		}}
	})
	return a.prices
}

// PricingURL is the price list used for a provider: the one set in its form,
// else the known one for its host (AiPrime). probe reports whether the URL
// is only a guess ({origin}/public/models) to accept in the AiPrime shape.
func PricingURL(p store.Provider) (url string, probe bool) {
	if p.PricingURL != "" {
		return p.PricingURL, false
	}
	if p.Kind == llm.KindOnline {
		return "", false
	}
	if u := provprice.AutoURL(p.BaseURL); u != "" {
		return u, false
	}
	if p.Kind == llm.KindOpenAICompat {
		return provprice.ProbeURL(p.BaseURL), true
	}
	return "", false
}

// ProviderPrices returns the provider's published price list, or nil when it
// has none (or it could not be read; err says why for a set URL).
func (a *Agent) ProviderPrices(ctx context.Context, p store.Provider, fresh bool) (*provprice.List, error) {
	url, probe := PricingURL(p)
	if url == "" {
		return nil, nil
	}
	l, err := a.priceCache().Lookup(ctx, url, fresh)
	if probe {
		if err != nil || l == nil || l.Shape != "aiprime" {
			return nil, nil
		}
	}
	return l, err
}

// IsManualPrice reports whether pricing has an exact entry for model that the
// user added or changed (an untouched built-in default does not count).
func IsManualPrice(pricing map[string]store.Price, model string) bool {
	v, ok := pricing[model]
	if !ok {
		return false
	}
	d, def := store.DefaultPricing()[model]
	return !def || d != v
}

// ResolvePrice picks the price used for cost accounting and the context
// window: a manual exact entry wins over everything, then the provider's
// published list, then the pricing table (prefix match).
func ResolvePrice(pricing map[string]store.Price, list *provprice.List, model string) (store.Price, string, bool) {
	tab, tabOK := LookupPrice(pricing, model)
	if IsManualPrice(pricing, model) {
		return tab, PriceManual, true
	}
	if m, ok := list.Get(model); ok && m.USD != nil {
		pr := store.Price{Input: m.USD.Input, Output: m.USD.Output, Cached: m.USD.Cached, Context: m.Context}
		if pr.Context == 0 && tabOK {
			pr.Context = tab.Context
		}
		return pr, PriceURL, true
	}
	if tabOK {
		return tab, PriceTable, true
	}
	return store.Price{}, "", false
}

// PriceFor resolves the price of one model of one provider.
func (a *Agent) PriceFor(ctx context.Context, p store.Provider, pricing map[string]store.Price, model string) (store.Price, string, bool) {
	l, _ := a.ProviderPrices(ctx, p, false)
	return ResolvePrice(pricing, l, model)
}
