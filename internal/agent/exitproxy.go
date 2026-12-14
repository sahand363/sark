package agent

import (
	"context"

	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/webtool"
)

// ExitProxyPass returns the saved exit-proxy password ("" when none).
func (a *Agent) ExitProxyPass() (string, error) {
	enc, err := a.st.GetKV(store.ExitProxyPassKey)
	if err != nil || enc == "" {
		return "", err
	}
	return a.box.Decrypt(enc)
}

// SetExitProxyPass saves (or, when empty, removes) the exit-proxy password.
func (a *Agent) SetExitProxyPass(p string) error {
	if p == "" {
		return a.st.SetKV(store.ExitProxyPassKey, "")
	}
	enc, err := a.box.Encrypt(p)
	if err != nil {
		return err
	}
	return a.st.SetKV(store.ExitProxyPassKey, enc)
}

// ExitProxyConfig builds the routing config from settings and the saved
// password (nil when no host is set).
func (a *Agent) ExitProxyConfig(set store.Settings) *webtool.ProxyConfig {
	ep := set.ExitProxy
	if ep.Host == "" {
		return nil
	}
	pass, _ := a.ExitProxyPass()
	return &webtool.ProxyConfig{Host: ep.Host, Port: ep.Port, User: ep.User, Pass: pass, Mode: ep.Mode, Domains: ep.Domains}
}

// webRoute attaches the exit-proxy rule and the call's "via" argument to ctx.
func (a *Agent) webRoute(ctx context.Context, e *runEnv, args map[string]any) (context.Context, error) {
	via := str(args, "via")
	if err := webtool.ValidVia(via); err != nil {
		return ctx, err
	}
	return webtool.WithRoute(ctx, a.ExitProxyConfig(e.settings), via), nil
}
