package server

import (
	"testing"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
)

func TestBuildModelRow(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	yes := true
	pricing := map[string]store.Price{"gpt-4o": {Input: 2.5, Output: 10, Context: 128000}, "acme/exact-1": {Input: 0.1, Output: 0.2, Cached: 0.05, Context: 32000}}

	// provider gives prices: they win, tags from metadata
	r := buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "openai/gpt-4o-mini"},
		&llm.ModelInfo{ID: "openai/gpt-4o-mini", Input: f(0.15), Output: f(0.6), Context: 128000, Modalities: []string{"text", "image"}, Tools: &yes}, pricing)
	if r.PriceFrom != "provider" || *r.Input != 0.15 || r.Context != 128000 {
		t.Fatalf("provider row: %+v", r)
	}
	if want := "cheap,fast,image,tools"; join(r.Tags) != want {
		t.Fatalf("tags %v, want %s", r.Tags, want)
	}
	// no provider price: prefix match in the pricing table
	r = buildModelRow(llm.KindOpenAI, store.ModelState{Model: "gpt-4o-2024-08-06"}, &llm.ModelInfo{ID: "gpt-4o-2024-08-06"}, pricing)
	if r.PriceFrom != "table" || *r.Input != 2.5 || r.Context != 128000 || r.Tools == nil || !*r.Tools {
		t.Fatalf("table row: %+v", r)
	}
	// exact entry (saved from the table's edit) = manual, with cached
	r = buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "acme/exact-1"}, &llm.ModelInfo{ID: "acme/exact-1"}, pricing)
	if r.PriceFrom != "manual" || *r.Cached != 0.05 || r.Context != 32000 {
		t.Fatalf("manual row: %+v", r)
	}
	// nothing known
	r = buildModelRow(llm.KindOpenAICompat, store.ModelState{Model: "zzz/unknown"}, nil, pricing)
	if r.PriceFrom != "unknown" || r.Input != nil || r.Tools != nil || len(r.Tags) != 0 {
		t.Fatalf("unknown row: %+v", r)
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
