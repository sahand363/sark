package browser

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/sahand363/sark/extension"
	"github.com/sahand363/sark/internal/devices"
)

// Per-call time limits for the user's PC. A call that runs out gets an error
// the model can act on (heavy page / slow link) instead of a generic one.
const maxSnapshotBytes = 16 << 20 // decompressed compact tree

var (
	pcCallTimeout     = 30 * time.Second
	pcSlowCallTimeout = 45 * time.Second // snapshot, screenshot, navigation
)

// errNoSnapshot means the extension predates the "snapshot" method.
var errNoSnapshot = errors.New("the sark extension has no snapshot method")

// remote drives the user's Chrome through the extension (device relay).
// Method names are part of docs/device-protocol.md ("browser" capability).
type remote struct {
	hub    *devices.Hub
	id     int64
	name   string
	noSnap atomic.Bool // old extension: use the raw DevTools path
}

func (r *remote) Label() string { return fmt.Sprintf("your PC's Chrome (%q)", r.name) }
func (r *remote) Remote() bool  { return true }
func (r *remote) Close()        {}

func (r *remote) call(ctx context.Context, method string, params, out any) error {
	return r.callT(ctx, pcCallTimeout, method, method, params, out)
}

// callT sends one request with a time limit; what names the step for errors.
func (r *remote) callT(ctx context.Context, limit time.Duration, what, method string, params, out any) error {
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	start := time.Now()
	err := r.hub.Call(ctx, r.id, method, params, out)
	if devices.IsCode(err, devices.ErrCodeOffline) {
		return fmt.Errorf("your PC (%q) is not connected: Chrome is closed, the PC is off, or the sark extension lost its connection. Nothing was done on the server browser instead", r.name)
	}
	if devices.IsCode(err, devices.ErrCodeDropped) {
		return fmt.Errorf("%s (%q, during %s). Nothing was done on the server browser instead", devices.DroppedMessage, r.name, what)
	}
	if devices.IsCode(err, devices.ErrCodeTimeout) {
		hint := ""
		if r.noSnap.Load() {
			hint = " " + r.updateHint()
		}
		return &devices.Error{Code: devices.ErrCodeTimeout, Message: fmt.Sprintf("your PC's Chrome (%q) did not answer %s within %d seconds. The page is probably very heavy or the PC's internet link is slow (a phone hotspot or VPN makes this likelier); the PC is still connected. Wait a moment and try once more, use browser_screenshot, or open a lighter page (for example the site's mobile version or a search results page) instead of retrying the same step many times.%s",
			r.name, what, int(time.Since(start).Round(time.Second).Seconds()), hint)}
	}
	return err
}

// version is the extension version the PC reported.
func (r *remote) version() string { return r.hub.DeviceVersion(r.id) }

func (r *remote) updateHint() string {
	v := r.version()
	if v == "" {
		v = "an old version"
	} else {
		v = "v" + v
	}
	return fmt.Sprintf("The sark extension on this PC is %s; tell the user to update it to v%s (Settings > Browser > Download the extension, unzip it over the old folder, then press Reload on sark in chrome://extensions): it reads heavy pages much faster over slow links.", v, extension.Version())
}

// Snapshot asks the extension for a compact snapshot built on the PC.
func (r *remote) Snapshot(ctx context.Context, tab string) (*compactTree, pageInfo, error) {
	var pi pageInfo
	if r.noSnap.Load() {
		return nil, pi, errNoSnapshot
	}
	var res struct {
		Page pageInfo       `json:"page"`
		Enc  string         `json:"enc"`
		Data string         `json:"data"`
		Tree *compactTree   `json:"tree"`
		Stat map[string]any `json:"stats"`
	}
	err := r.callT(ctx, pcSlowCallTimeout, "the page snapshot", "snapshot", map[string]any{"tab": tab, "gzip": true}, &res)
	if devices.IsCode(err, devices.ErrCodeUnsupported) {
		r.noSnap.Store(true)
		return nil, pi, errNoSnapshot
	}
	if err != nil {
		return nil, pi, err
	}
	t := res.Tree
	if t == nil {
		raw, err := base64.StdEncoding.DecodeString(res.Data)
		if err != nil {
			return nil, pi, fmt.Errorf("bad snapshot from the extension: %v", err)
		}
		if res.Enc == "gzip" {
			zr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				return nil, pi, fmt.Errorf("bad snapshot from the extension: %v", err)
			}
			raw, err = io.ReadAll(io.LimitReader(zr, maxSnapshotBytes+1))
			if err != nil {
				return nil, pi, fmt.Errorf("bad snapshot from the extension: %v", err)
			}
			if len(raw) > maxSnapshotBytes {
				return nil, pi, errors.New("the snapshot from the extension is too large")
			}
		}
		t = &compactTree{}
		if err := json.Unmarshal(raw, t); err != nil {
			return nil, pi, fmt.Errorf("bad snapshot from the extension: %v", err)
		}
	}
	if t.V != compactVersion {
		return nil, pi, fmt.Errorf("the extension sent snapshot format %d, this server reads %d; update sark or the extension", t.V, compactVersion)
	}
	return t, res.Page, nil
}

func (r *remote) Tabs(ctx context.Context) ([]Tab, error) {
	var out struct {
		Tabs []Tab `json:"tabs"`
	}
	err := r.call(ctx, "tabs.list", nil, &out)
	return out.Tabs, err
}

func (r *remote) NewTab(ctx context.Context, url string) (Tab, error) {
	var t Tab
	err := r.callT(ctx, pcSlowCallTimeout, "opening a tab", "tabs.new", map[string]any{"url": url}, &t)
	return t, err
}

func (r *remote) CloseTab(ctx context.Context, id string) error {
	return r.call(ctx, "tabs.close", map[string]any{"tab": id}, nil)
}

func (r *remote) SelectTab(ctx context.Context, id string) error {
	return r.call(ctx, "tabs.select", map[string]any{"tab": id}, nil)
}

func (r *remote) CDP(ctx context.Context, tab, method string, params, out any) error {
	if !AllowedMethods[method] {
		return fmt.Errorf("DevTools method %s is not allowed", method)
	}
	if params == nil {
		params = map[string]any{}
	}
	limit := pcCallTimeout
	switch method {
	case "Accessibility.getFullAXTree", "Page.captureScreenshot", "Page.navigate", "Page.reload", "Page.navigateToHistoryEntry":
		limit = pcSlowCallTimeout
	}
	return r.callT(ctx, limit, method, "cdp", map[string]any{"tab": tab, "method": method, "params": params}, out)
}

func (r *remote) Call(ctx context.Context, tab, fn, objectID string, args []any, out any) error {
	if _, err := pageFn(fn); err != nil {
		return err
	}
	if args == nil {
		args = []any{}
	}
	var res struct {
		Value json.RawMessage `json:"value"`
	}
	p := map[string]any{"tab": tab, "fn": fn, "args": args}
	if objectID != "" {
		p["object_id"] = objectID
	}
	if err := r.call(ctx, "page.call", p, &res); err != nil {
		return err
	}
	if out != nil && len(res.Value) > 0 {
		return json.Unmarshal(res.Value, out)
	}
	return nil
}
