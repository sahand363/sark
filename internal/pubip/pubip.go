// Package pubip finds this server's public IP address.
package pubip

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

var (
	mu     sync.Mutex
	cached string
	at     time.Time
)

// Detect asks IP-echo services (then falls back to the outgoing interface
// address). Results are cached for 10 minutes. "" when nothing worked.
func Detect(ctx context.Context) string {
	mu.Lock()
	if cached != "" && time.Since(at) < 10*time.Minute {
		defer mu.Unlock()
		return cached
	}
	mu.Unlock()
	ip := detect(ctx)
	if ip != "" {
		mu.Lock()
		cached, at = ip, time.Now()
		mu.Unlock()
	}
	return ip
}

func detect(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for _, u := range []string{"https://api.ipify.org", "https://ifconfig.me/ip", "https://ifconfig.co/ip"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		req.Header.Set("User-Agent", "curl/8")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
			resp.Body.Close()
			if ip := net.ParseIP(strings.TrimSpace(string(b))); ip != nil {
				return ip.String()
			}
		}
	}
	if c, err := net.Dial("udp", "1.1.1.1:80"); err == nil {
		defer c.Close()
		return c.LocalAddr().(*net.UDPAddr).IP.String()
	}
	return ""
}
