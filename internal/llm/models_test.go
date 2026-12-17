package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

const openRouterSample = `{"data":[
 {"id":"openai/gpt-4o-mini","name":"OpenAI: GPT-4o-mini","context_length":128000,
  "architecture":{"modality":"text+image->text","input_modalities":["text","image","file"],"output_modalities":["text"]},
  "pricing":{"prompt":"0.00000015","completion":"0.0000006","input_cache_read":"0.000000075","request":"0"},
  "top_provider":{"context_length":128000},
  "supported_parameters":["max_tokens","temperature","tools","tool_choice","response_format"]},
 {"id":"deepseek/deepseek-r1","name":"DeepSeek: R1","context_length":0,
  "architecture":{"modality":"text->text"},
  "pricing":{"prompt":0.0000004,"completion":"0.000002"},
  "top_provider":{"context_length":163840},
  "supported_parameters":["reasoning","include_reasoning","max_tokens"]},
 {"id":"openrouter/auto","name":"Auto Router","context_length":2000000,
  "pricing":{"prompt":"-1","completion":"-1"}},
 {"id":"plain-model"}
]}`

func TestParseModelListOpenRouter(t *testing.T) {
	infos, err := ParseModelList([]byte(openRouterSample))
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 4 {
		t.Fatalf("got %d models", len(infos))
	}
	m := infos[0]
	if m.Name != "OpenAI: GPT-4o-mini" || m.Context != 128000 || *m.Input != 0.15 || *m.Output != 0.6 || *m.Cached != 0.075 {
		t.Fatalf("gpt-4o-mini: %+v in=%v out=%v cached=%v", m, *m.Input, *m.Output, *m.Cached)
	}
	if !*m.Tools || *m.Reasoning || len(m.Modalities) != 3 || m.Modalities[1] != "image" {
		t.Fatalf("gpt-4o-mini caps: %+v", m)
	}
	r1 := infos[1]
	if *r1.Input != 0.4 || *r1.Output != 2 || r1.Cached != nil || r1.Context != 163840 || *r1.Tools || !*r1.Reasoning {
		t.Fatalf("r1: %+v", r1)
	}
	if len(r1.Modalities) != 1 || r1.Modalities[0] != "text" {
		t.Fatalf("r1 modalities from modality string: %v", r1.Modalities)
	}
	if infos[2].Input != nil || infos[2].Output != nil {
		t.Fatalf("negative (varies) price must be unknown: %+v", infos[2])
	}
	p := infos[3]
	if p.Input != nil || p.Tools != nil || p.Context != 0 || p.Name != "" {
		t.Fatalf("plain model should have no metadata: %+v", p)
	}
}

func TestListModelsDetailedCompat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "nope", 401)
			return
		}
		w.Write([]byte(openRouterSample))
	}))
	defer srv.Close()
	pc := ProviderConfig{Kind: KindOpenAICompat, BaseURL: srv.URL + "/v1", APIKey: "k"}
	infos, err := ListModelsDetailed(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if infos[0].ID != "deepseek/deepseek-r1" || infos[len(infos)-1].ID != "plain-model" {
		t.Fatalf("not sorted: %v", ModelIDs(infos))
	}
	ids, err := ListModels(context.Background(), pc)
	if err != nil || len(ids) != 4 || ids[0] != "deepseek/deepseek-r1" {
		t.Fatalf("ListModels: %v %v", ids, err)
	}
}
