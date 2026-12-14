package browser

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sahand363/sark/internal/devices"
)

// remote drives the user's Chrome through the extension (device relay).
// Method names are part of docs/device-protocol.md ("browser" capability).
type remote struct {
	hub  *devices.Hub
	id   int64
	name string
}

func (r *remote) Label() string { return fmt.Sprintf("your PC's Chrome (%q)", r.name) }
func (r *remote) Remote() bool  { return true }
func (r *remote) Close()        {}

func (r *remote) call(ctx context.Context, method string, params, out any) error {
	err := r.hub.Call(ctx, r.id, method, params, out)
	if devices.IsCode(err, devices.ErrCodeOffline) {
		return fmt.Errorf("your PC (%q) is not connected: Chrome is closed, the PC is off, or the sark extension lost its connection. Nothing was done on the server browser instead", r.name)
	}
	return err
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
	err := r.call(ctx, "tabs.new", map[string]any{"url": url}, &t)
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
	return r.call(ctx, "cdp", map[string]any{"tab": tab, "method": method, "params": params}, out)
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
