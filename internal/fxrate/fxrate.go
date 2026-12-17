// Package fxrate keeps the free-market USD rate in Toman for the model
// table's Toman prices. It reads public, keyless sources in order and keeps
// the last good value:
//
//  1. tgju.org  (https://call1.tgju.org/ajax.json, "price_dollar_rl": the
//     free-market dollar, in Rial; divided by 10)
//  2. Wallex    (https://api.wallex.ir/v1/markets, USDTTMN: Tether in Toman,
//     which tracks the free-market dollar closely)
//
// Values outside sane bounds are refused, so a source that changes its unit
// (Rial vs Toman) or breaks is skipped instead of shown.
package fxrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sane bounds for 1 USD in Toman. Wide on purpose: they only catch unit
// mix-ups (Rial is 10×) and garbage, not real moves.
const (
	MinToman = 20_000
	MaxToman = 5_000_000
)

// Refresh is how old the cached rate may get before it is fetched again.
const Refresh = 6 * time.Hour

// retryAfterFail: after every source failed, wait this long before trying again.
const retryAfterFail = 15 * time.Minute

// Source is one place the rate can be read from.
type Source struct {
	Name  string
	URL   string
	Parse func(body []byte) (float64, error) // returns Toman
}

// DefaultSources are tried in this order.
func DefaultSources() []Source {
	return []Source{
		{Name: "tgju.org (free-market USD)", URL: "https://call1.tgju.org/ajax.json", Parse: ParseTGJU},
		{Name: "Wallex (USDT/Toman)", URL: "https://api.wallex.ir/v1/markets", Parse: ParseWallex},
	}
}

// Rate is a fetched rate.
type Rate struct {
	Toman  float64   `json:"toman"`            // 1 USD in Toman
	Source string    `json:"source,omitempty"` // which source gave it
	At     time.Time `json:"-"`                // when it was fetched
	AtUnix int64     `json:"at,omitempty"`     // the same, Unix seconds (for the panel)
	Error  string    `json:"error,omitempty"`  // last fetch error (the value may be older)
}

// Fetcher caches the rate and refreshes it in the background.
type Fetcher struct {
	Sources []Source
	// Get downloads a URL (the server passes a fetch that follows the exit
	// proxy rules).
	Get func(ctx context.Context, url string) ([]byte, error)

	mu       sync.Mutex
	last     Rate // last good value (zero if never)
	lastErr  string
	tried    time.Time
	fetching bool
}

// Current returns the cached rate without waiting. When it is missing or
// older than Refresh, a background refresh starts.
func (f *Fetcher) Current() Rate {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.last
	r.Error = f.lastErr
	stale := f.last.Toman == 0 || time.Since(f.last.At) > Refresh
	if stale && !f.fetching && (f.tried.IsZero() || time.Since(f.tried) > retryAfterFail) {
		f.fetching = true
		f.tried = time.Now()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			_, _ = f.Refresh(ctx)
		}()
	}
	return r
}

// Refresh tries the sources in order now. On failure the last good value
// stays and the error is returned (and kept for Current).
func (f *Fetcher) Refresh(ctx context.Context) (Rate, error) {
	var errs []string
	for _, s := range f.Sources {
		v, err := f.try(ctx, s)
		if err != nil {
			errs = append(errs, s.Name+": "+err.Error())
			continue
		}
		now := time.Now()
		r := Rate{Toman: v, Source: s.Name, At: now, AtUnix: now.Unix()}
		f.mu.Lock()
		f.last, f.lastErr, f.fetching, f.tried = r, "", false, time.Now()
		f.mu.Unlock()
		return r, nil
	}
	err := errors.New(strings.Join(errs, "; "))
	if len(errs) == 0 {
		err = errors.New("no sources")
	}
	f.mu.Lock()
	f.lastErr, f.fetching, f.tried = err.Error(), false, time.Now()
	r := f.last
	f.mu.Unlock()
	return r, err
}

func (f *Fetcher) try(ctx context.Context, s Source) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	body, err := f.Get(ctx, s.URL)
	if err != nil {
		return 0, err
	}
	v, err := s.Parse(body)
	if err != nil {
		return 0, err
	}
	if err := checkBounds(v); err != nil {
		return 0, err
	}
	return v, nil
}

func checkBounds(toman float64) error {
	if toman < MinToman || toman > MaxToman {
		return fmt.Errorf("value %.0f Toman is outside %d–%d (unit changed?)", toman, MinToman, MaxToman)
	}
	return nil
}

// ParseNumber reads "2,865,000", "۲٬۸۶۵٬۰۰۰", "294126.0000" or a JSON number.
func ParseNumber(s string) (float64, error) {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r >= '0' && r <= '9', r == '.':
			b.WriteRune(r)
		case r >= '۰' && r <= '۹': // Persian digits
			b.WriteRune('0' + (r - '۰'))
		case r >= '٠' && r <= '٩': // Arabic-Indic digits
			b.WriteRune('0' + (r - '٠'))
		case r == ',' || r == '٬' || r == '،' || r == ' ' || r == '"':
			// thousands separators
		case r == '٫': // Persian decimal separator
			b.WriteRune('.')
		default:
			return 0, fmt.Errorf("not a number: %q", s)
		}
	}
	if b.Len() == 0 {
		return 0, fmt.Errorf("empty number")
	}
	return strconv.ParseFloat(b.String(), 64)
}

// ParseTGJU reads tgju's ajax.json: current.price_dollar_rl.p is in Rial.
func ParseTGJU(body []byte) (float64, error) {
	var out struct {
		Current map[string]struct {
			P json.RawMessage `json:"p"`
		} `json:"current"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf("unexpected answer: %v", err)
	}
	item, ok := out.Current["price_dollar_rl"]
	if !ok || len(item.P) == 0 {
		return 0, errors.New("no price_dollar_rl in the answer")
	}
	rial, err := ParseNumber(string(item.P))
	if err != nil {
		return 0, err
	}
	return rial / 10, nil
}

// ParseWallex reads Wallex's markets list: result.symbols.USDTTMN.stats.lastPrice
// is in Toman (the market quotes TMN).
func ParseWallex(body []byte) (float64, error) {
	var out struct {
		Result struct {
			Symbols map[string]struct {
				QuoteAsset string `json:"quoteAsset"`
				Stats      struct {
					LastPrice json.RawMessage `json:"lastPrice"`
					BidPrice  json.RawMessage `json:"bidPrice"`
				} `json:"stats"`
			} `json:"symbols"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf("unexpected answer: %v", err)
	}
	m, ok := out.Result.Symbols["USDTTMN"]
	if !ok {
		return 0, errors.New("no USDTTMN market in the answer")
	}
	raw := m.Stats.LastPrice
	if len(raw) == 0 || string(raw) == "null" || string(raw) == `"-"` {
		raw = m.Stats.BidPrice
	}
	v, err := ParseNumber(string(raw))
	if err != nil {
		return 0, err
	}
	if strings.EqualFold(m.QuoteAsset, "IRR") || strings.EqualFold(m.QuoteAsset, "RLS") {
		v /= 10
	}
	return v, nil
}
