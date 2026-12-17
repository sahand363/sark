package server

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/sahand363/sark/internal/fxrate"
	"github.com/sahand363/sark/internal/webtool"
)

var (
	fxOnce sync.Once
	fx     *fxrate.Fetcher
)

// fxFetcher is the shared USD→Toman rate cache. Its downloads follow the
// exit-proxy rules like the agent's web_fetch (direct unless a rule says
// otherwise).
func (s *Server) fxFetcher() *fxrate.Fetcher {
	fxOnce.Do(func() {
		fx = &fxrate.Fetcher{Sources: fxrate.DefaultSources(), Get: func(ctx context.Context, url string) ([]byte, error) {
			set, err := s.st.GetSettings()
			if err == nil && s.ag != nil {
				ctx = webtool.WithRoute(ctx, s.ag.ExitProxyConfig(set), "")
			}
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
	return fx
}

// usdToman reports the rate used for Toman prices: the manual one from
// Settings when set, else the automatic one (fetched in the background;
// never waits). ?refresh=1 fetches now.
func (s *Server) usdToman(w http.ResponseWriter, r *http.Request) {
	f := s.fxFetcher()
	auto := f.Current()
	if r.URL.Query().Get("refresh") != "" {
		_, _ = f.Refresh(r.Context())
		auto = f.Current()
	}
	set, _ := s.st.GetSettings()
	res := map[string]any{"auto": auto, "manual": set.UsdTomanRate, "rate": auto.Toman, "from": "auto"}
	if set.UsdTomanRate > 0 {
		res["rate"], res["from"] = set.UsdTomanRate, "manual"
	} else if auto.Toman == 0 {
		res["from"] = "none"
	}
	writeJSON(w, res)
}
