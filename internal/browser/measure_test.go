package browser

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/store"
)

// throttle forwards TCP to target, limiting the client->server direction
// (the PC's upload) to bps bits per second and adding rtt/2 each way.
func throttle(t *testing.T, target string, bps int, rtt time.Duration) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			go func() { // upload: rate limited
				defer s.Close()
				buf := make([]byte, 16<<10)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						time.Sleep(time.Duration(float64(n*8) / float64(bps) * float64(time.Second)))
						if _, werr := s.Write(buf[:n]); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
			go func() {
				defer c.Close()
				time.Sleep(rtt / 2)
				_, _ = io.Copy(c, s)
			}()
		}
	}()
	return ln.Addr().String()
}

// TestMeasureSlowLink (SARK_MEASURE=1): a heavy page through the relay over
// a throttled PC upload, raw DevTools tree (extension 0.3.0) vs compact
// snapshot (0.3.3). SARK_MEASURE_KBPS sets the upload (default 4000 kbit/s).
func TestMeasureSlowLink(t *testing.T) {
	if os.Getenv("SARK_MEASURE") == "" {
		t.Skip("set SARK_MEASURE=1")
	}
	needChromium(t)
	kbps := 4000
	if v, _ := strconv.Atoi(os.Getenv("SARK_MEASURE_KBPS")); v > 0 {
		kbps = v
	}
	cards := 2000
	if v, _ := strconv.Atoi(os.Getenv("SARK_MEASURE_CARDS")); v > 0 {
		cards = v
	}
	html := heavyPage(cards)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	}))
	defer page.Close()
	m, st := newManager(t)
	m.Hub.OnEvent = m.OnDeviceEvent
	relay := httptest.NewServer(m.Hub.Handler())
	defer relay.Close()
	addr := throttle(t, strings.TrimPrefix(relay.URL, "http://"), kbps*1000, 300*time.Millisecond)
	wsURL := "ws://" + addr + "/api/devices/ws"
	tok := devices.NewToken()
	dev := store.Device{Name: "Slow PC", Kind: devices.KindChrome, TokenHash: devices.HashToken(tok)}
	_ = st.AddDevice(&dev)
	_ = m.SetCurrent(5, &Target{Device: dev.ID})
	s := m.Session(5)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	env := Env{ChatID: 5, ChatTitle: "measure"}
	l, err := launchLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fc := &fakeChrome{l: l, created: map[string]bool{}, allow: true}
	fc.run(t, wsURL, tok)
	for i := 0; i < 100 && !m.Hub.Online(dev.ID); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := s.Navigate(ctx, env, page.URL); err != nil && !devices.IsCode(err, devices.ErrCodeTimeout) {
		t.Logf("navigate: %v", err)
	}
	// new path first: a timed-out raw answer keeps the slow link busy for a while
	t0 := time.Now()
	out, err := s.Snapshot(ctx, env)
	t.Logf("NEW path (compact snapshot over %d kbit/s): %v, err=%v, %d chars", kbps, time.Since(t0).Round(time.Millisecond), err, len(out))
	if err != nil {
		t.Fatal(err)
	}
	t0 = time.Now()
	sn, _, _ := cdpSnapshotTimed(ctx, l, s)
	t.Logf("  of which building it next to the browser: %v (%d raw nodes -> %d)", time.Since(t0).Round(time.Millisecond), sn.Total, len(sn.Nodes))

	s.mu.Lock()
	s.drv.(*remote).noSnap.Store(true)
	s.mu.Unlock()
	t0 = time.Now()
	out, err = s.Snapshot(ctx, env)
	t.Logf("OLD path (raw getFullAXTree over %d kbit/s): %v, err=%v, %d chars", kbps, time.Since(t0).Round(time.Millisecond), err, len(out))
}

func cdpSnapshotTimed(ctx context.Context, l *local, s *Session) (*compactTree, string, error) {
	s.mu.Lock()
	tab := s.tab
	s.mu.Unlock()
	ct, err := cdpSnapshot(ctx, l, tab)
	return ct, tab, err
}
