package provprice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

const aiprimeJSON = `{"fx_toman_per_usd":294000,"updated_at":"2026-12-17T10:00:00Z","data":[
{"id":"glm-5.3-flash","name":"Z.ai: GLM 5.3 Flash","context_window":1048576,"capabilities":["text","streaming","reasoning","vision"],"rank":1,"pinned":true,
 "usd_per_1m":{"input":0.075543,"output":0.279788,"cached_input":0.016788},"toman_per_1m":{"input":22210,"output":82258},
 "busy_max_usd_per_1m":{"input":0.134996,"output":0.499982},"busy_max_toman_per_1m":{"input":39689,"output":146995}},
{"id":"kimi-k3","name":"kimi-k3","context_window":262144,"capabilities":["text"],"rank":5,
 "usd_per_1m":{"input":0.6,"output":2.5},"toman_per_1m":{"input":176400,"output":735000},"busy_max_usd_per_1m":null,"busy_max_toman_per_1m":null}]}`

func TestParseAiPrime(t *testing.T) {
	l, err := Parse([]byte(aiprimeJSON))
	if err != nil {
		t.Fatal(err)
	}
	if l.Shape != "aiprime" || l.FX != 294000 || len(l.Models) != 2 {
		t.Fatalf("list: %+v", l)
	}
	m, _ := l.Get("glm-5.3-flash")
	if m.USD.Input != 0.075543 || m.USD.Cached != 0.016788 || m.Toman.Output != 82258 || m.PeakUSD.Output != 0.499982 || m.PeakToman.Input != 39689 {
		t.Fatalf("prices: %+v", m)
	}
	if m.Context != 1048576 || !*m.Reasoning || !*m.Vision || m.Tools != nil || m.Rank != 1 || !m.Pinned {
		t.Fatalf("meta: %+v", m)
	}
	k, _ := l.Get("kimi-k3")
	if k.PeakUSD != nil || k.PeakToman != nil || k.Name != "" || *k.Vision {
		t.Fatalf("kimi: %+v", k)
	}
}

func TestParseOpenRouter(t *testing.T) {
	l, err := Parse([]byte(`{"data":[{"id":"a/b","context_length":8000,"pricing":{"prompt":"0.000001","completion":"0.000002"},"architecture":{"input_modalities":["text","image"]},"supported_parameters":["tools"]},{"id":"free/x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	m, ok := l.Get("a/b")
	if l.Shape != "openrouter" || !ok || m.USD.Input != 1 || m.USD.Output != 2 || m.Context != 8000 || !*m.Vision || !*m.Tools {
		t.Fatalf("%+v %+v", l, m)
	}
	if _, ok := l.Get("free/x"); ok {
		t.Fatal("unpriced model kept")
	}
}

func TestAutoURL(t *testing.T) {
	if u := AutoURL("https://api.aiprime.shop/v1"); u != "https://api.aiprime.shop/public/models" {
		t.Fatal(u)
	}
	if u := AutoURL("https://openrouter.ai/api/v1"); u != "" {
		t.Fatal(u)
	}
	if u := ProbeURL("http://127.0.0.1:9/v1"); u != "http://127.0.0.1:9/public/models" {
		t.Fatal(u)
	}
}

func TestCacheHTTP(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.URL.Path != "/public/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(aiprimeJSON))
	}))
	defer srv.Close()
	c := &Cache{TTL: time.Hour, Get: func(ctx context.Context, url string) ([]byte, error) {
		resp, err := http.Get(url)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		b := make([]byte, 0, 4096)
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			b = append(b, buf[:n]...)
			if err != nil {
				break
			}
		}
		return b, nil
	}}
	for i := 0; i < 3; i++ {
		l, err := c.Lookup(context.Background(), ProbeURL(srv.URL+"/v1"), false)
		if err != nil || l.FX != 294000 {
			t.Fatal(l, err)
		}
	}
	if hits != 1 {
		t.Fatalf("cache: %d fetches", hits)
	}
	if _, err := c.Lookup(context.Background(), srv.URL+"/nope", false); err == nil {
		t.Fatal("bad list accepted")
	}
}
