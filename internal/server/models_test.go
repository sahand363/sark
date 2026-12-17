package server

import (
	"testing"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/provprice"
	"github.com/sahand363/sark/internal/store"
)

func TestBuildModelRow(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	yes := true
	pricing := map[string]store.Price{"gpt-4o": {Input: 2.5, Output: 10, Context: 128000}, "acme/exact-1": {Input: 0.1, Output: 0.2, Cached: 0.05, Context: 32000}}

	// provider gives prices: they win, tags from metadata
	r := buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "openai/gpt-4o-mini"},
		&llm.ModelInfo{ID: "openai/gpt-4o-mini", Input: f(0.15), Output: f(0.6), Context: 128000, Modalities: []string{"text", "image"}, Tools: &yes}, nil, pricing)
	if r.PriceFrom != "provider" || *r.Input != 0.15 || r.Context != 128000 {
		t.Fatalf("provider row: %+v", r)
	}
	if want := "cheap,fast,image,tools"; join(r.Tags) != want {
		t.Fatalf("tags %v, want %s", r.Tags, want)
	}
	// no provider price: prefix match in the pricing table
	r = buildModelRow(llm.KindOpenAI, store.ModelState{Model: "gpt-4o-2024-08-06"}, &llm.ModelInfo{ID: "gpt-4o-2024-08-06"}, nil, pricing)
	if r.PriceFrom != "table" || *r.Input != 2.5 || r.Context != 128000 || r.Tools == nil || !*r.Tools {
		t.Fatalf("table row: %+v", r)
	}
	// exact entry (saved from the table's edit) = manual, with cached
	r = buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "acme/exact-1"}, &llm.ModelInfo{ID: "acme/exact-1"}, nil, pricing)
	if r.PriceFrom != "manual" || *r.Cached != 0.05 || r.Context != 32000 {
		t.Fatalf("manual row: %+v", r)
	}
	// nothing known
	r = buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "zzz/unknown"}, nil, nil, pricing)
	if r.PriceFrom != "unknown" || r.Input != nil || r.Tools != nil || len(r.Tags) != 0 {
		t.Fatalf("unknown row: %+v", r)
	}
}

func TestBuildModelRowPriceList(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	l, err := provprice.Parse([]byte(`{"fx_toman_per_usd":294000,"data":[
{"id":"glm-5.3-flash","name":"Z.ai: GLM 5.3 Flash","context_window":1048576,"capabilities":["text","reasoning","vision"],"rank":1,"pinned":true,
 "usd_per_1m":{"input":0.075543,"output":0.279788,"cached_input":0.016788},"toman_per_1m":{"input":22210,"output":82258},
 "busy_max_usd_per_1m":{"input":0.134996,"output":0.499982},"busy_max_toman_per_1m":{"input":39689,"output":146995}},
{"id":"kimi-k3","context_window":262144,"capabilities":["text"],"rank":5,"usd_per_1m":{"input":0.6,"output":2.5},"toman_per_1m":{"input":176400,"output":735000},"busy_max_usd_per_1m":null}]}`))
	if err != nil {
		t.Fatal(err)
	}
	pricing := store.DefaultPricing()
	// the list beats prices in /models; Toman, peak, rank, tags from capabilities
	r := buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "glm-5.3-flash"}, &llm.ModelInfo{ID: "glm-5.3-flash", Input: f(9), Output: f(9)}, l, pricing)
	if r.PriceFrom != "url" || *r.Input != 0.075543 || *r.TomanOut != 82258 || *r.PeakIn != 0.134996 || *r.PeakTomanOut != 146995 ||
		r.Context != 1048576 || r.Rank != 1 || !r.Pinned || r.Name != "Z.ai: GLM 5.3 Flash" {
		t.Fatalf("row: %+v", r)
	}
	if want := "cheap,fast,image,thinking"; join(r.Tags) != want {
		t.Fatalf("tags %v, want %s", r.Tags, want)
	}
	r = buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "kimi-k3"}, &llm.ModelInfo{ID: "kimi-k3"}, l, pricing)
	if r.PriceFrom != "url" || r.PeakIn != nil || r.Tools != nil || len(r.Tags) != 0 {
		t.Fatalf("kimi: %+v", r)
	}
	// the user's exact entry wins over the list
	pricing["kimi-k3"] = store.Price{Input: 1, Output: 2}
	if r = buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "kimi-k3"}, nil, l, pricing); r.PriceFrom != "manual" || *r.Input != 1 || r.TomanIn != nil || r.Context != 262144 {
		t.Fatalf("manual: %+v", r)
	}
}

func join(xs []string) string {
	s := ""
	for i, x := range xs {
		if i > 0 {
			s += ","
		}
		s += x
	}
	return s
}
