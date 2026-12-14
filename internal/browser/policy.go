package browser

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sahand363/sark/internal/webtool"
)

// AllowedMethods are the DevTools commands sark sends. The extension has the
// same list and refuses anything else, so a compromised server still cannot
// read cookies, storage or saved passwords through it.
var AllowedMethods = map[string]bool{
	"Accessibility.enable": true, "Accessibility.getFullAXTree": true,
	"DOM.enable": true, "DOM.getDocument": true, "DOM.querySelectorAll": true, "DOM.describeNode": true,
	"DOM.getBoxModel": true, "DOM.getContentQuads": true, "DOM.scrollIntoViewIfNeeded": true, "DOM.focus": true,
	"DOM.resolveNode": true, "Runtime.releaseObject": true,
	"Input.dispatchMouseEvent": true, "Input.dispatchKeyEvent": true, "Input.insertText": true,
	"Page.enable": true, "Page.navigate": true, "Page.reload": true, "Page.stopLoading": true,
	"Page.getNavigationHistory": true, "Page.navigateToHistoryEntry": true, "Page.captureScreenshot": true,
	"Page.getLayoutMetrics": true, "Page.bringToFront": true, "Page.handleJavaScriptDialog": true,
}

// CheckURL decides whether the agent may open u. remote = the user's PC:
// only http(s) (and about:blank), and never a denied site.
func CheckURL(raw string, remote bool, deny []string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "about:blank" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("bad URL %q", raw)
	}
	switch u.Scheme {
	case "http", "https":
	case "file":
		if remote {
			return errors.New("file:// pages on your PC are off limits to sark")
		}
	default:
		if remote {
			return fmt.Errorf("sark may only open http:// and https:// pages in your Chrome (not %s:)", u.Scheme)
		}
		return fmt.Errorf("url must start with http://, https:// or file:// (not %s:)", u.Scheme)
	}
	if remote && Denied(u.Hostname(), deny) {
		return fmt.Errorf("%s is on the blocked sites list (Settings > Browser); sark may not open it in your Chrome", u.Hostname())
	}
	return nil
}

// Denied reports whether host is a listed site or a subdomain of one.
func Denied(host string, deny []string) bool {
	h := webtool.NormalizeDomain(strings.Trim(host, "[]"))
	if h == "" {
		return false
	}
	for _, d := range deny {
		n := webtool.NormalizeDomain(d)
		if n != "" && (h == n || strings.HasSuffix(h, "."+n)) {
			return true
		}
	}
	return false
}

func webtoolMode(ctx context.Context) (string, error) { return webtool.BrowserRouteMode(ctx) }
