package fxrate

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const tgjuSample = `{"current":{"zinc":{"p":"2575.6"},"price_dollar_rl":{"p":"2,865,000","h":"2,895,000","ts":"2026-12-17 16:07:33"}}}`
const wallexSample = `{"result":{"symbols":{"BTCTMN":{"quoteAsset":"TMN","stats":{"lastPrice":"1"}},"USDTTMN":{"symbol":"USDTTMN","quoteAsset":"TMN","stats":{"bidPrice":"294129.0000000000000000","lastPrice":"294126.0000000000000000"}}}},"success":true}`

func TestParse(t *testing.T) {
	if v, err := ParseTGJU([]byte(tgjuSample)); err != nil || v != 286500 {
		t.Fatalf("tgju: %v %v (Rial must become Toman)", v, err)
	}
	if v, err := ParseWallex([]byte(wallexSample)); err != nil || v != 294126 {
		t.Fatalf("wallex: %v %v", v, err)
	}
	for in, want := range map[string]float64{`"۲٬۸۶۵٬۰۰۰"`: 2865000, "294126.5": 294126.5, `"1,234"`: 1234} {
		if v, err := ParseNumber(in); err != nil || v != want {
			t.Errorf("ParseNumber(%s) = %v, %v", in, v, err)
		}
	}
	if _, err := ParseNumber("abc"); err == nil {
		t.Error("garbage parsed")
	}
	if _, err := ParseTGJU([]byte(`{"current":{}}`)); err == nil {
		t.Error("missing key accepted")
	}
}

func get(ctx context.Context, url string) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func TestFallbackBoundsAndLastGood(t *testing.T) {
	var tgju, wallex atomic.Value
	tgju.Store(tgjuSample)
	wallex.Store(wallexSample)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tgju") {
			io.WriteString(w, tgju.Load().(string))
			return
		}
		io.WriteString(w, wallex.Load().(string))
	}))
	defer srv.Close()
	f := &Fetcher{Get: get, Sources: []Source{
		{Name: "tgju", URL: srv.URL + "/tgju", Parse: ParseTGJU},
		{Name: "wallex", URL: srv.URL + "/wallex", Parse: ParseWallex},
	}}
	ctx := context.Background()
	if r, err := f.Refresh(ctx); err != nil || r.Toman != 286500 || r.Source != "tgju" {
		t.Fatalf("first source: %+v %v", r, err)
	}
	// tgju switches to Toman-in-a-Rial-field nonsense far out of bounds -> fallback
	tgju.Store(`{"current":{"price_dollar_rl":{"p":"99"}}}`)
	if r, err := f.Refresh(ctx); err != nil || r.Toman != 294126 || r.Source != "wallex" {
		t.Fatalf("fallback: %+v %v", r, err)
	}
	// both broken -> keep the last good value, report the error
	tgju.Store(`garbage`)
	wallex.Store(`{"result":{"symbols":{"USDTTMN":{"quoteAsset":"TMN","stats":{"lastPrice":"2941260000"}}}}}`)
	r, err := f.Refresh(ctx)
	if err == nil || r.Toman != 294126 || r.Source != "wallex" {
		t.Fatalf("last good: %+v %v", r, err)
	}
	if c := f.Current(); c.Toman != 294126 || c.Error == "" {
		t.Fatalf("current after failure: %+v", c)
	}
}

func TestCurrentRefreshesInBackground(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tgjuSample) }))
	defer srv.Close()
	f := &Fetcher{Get: get, Sources: []Source{{Name: "tgju", URL: srv.URL, Parse: ParseTGJU}}}
	if c := f.Current(); c.Toman != 0 {
		t.Fatalf("first call must not wait: %+v", c)
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.Current().Toman == 0 {
		if time.Now().After(deadline) {
			t.Fatal("background refresh never landed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
