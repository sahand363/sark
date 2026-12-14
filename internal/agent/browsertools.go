package agent

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sahand363/sark/internal/browser"
	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/webtool"
)

// Interactive browser tools: one persistent browser per chat (the server's
// headless Chromium, or the user's own Chrome through the extension), read
// with accessibility snapshots and driven by element refs.

// sessionToolNames are the tools handled by browserTool.
var sessionToolNames = map[string]bool{
	"browser_use": true, "browser_snapshot": true, "browser_navigate": true, "browser_click": true,
	"browser_type": true, "browser_select": true, "browser_press": true, "browser_hover": true,
	"browser_tabs": true, "browser_wait": true,
}

// screenshotToolDef is browser_screenshot: the current tab of the chat's
// browser, or (with url) a one-off server screenshot at a device size.
func screenshotToolDef(oneOff bool) llm.ToolDef {
	desc := "Take a screenshot of the current tab of this chat's browser (server or the user's PC, see browser_use) and look at it. Prefer browser_snapshot for reading and acting; use a screenshot only when the look matters or the snapshot is not enough."
	props := `"properties":{}`
	if oneOff {
		desc += " With url: instead load that URL in a fresh headless Chromium on the server at phone (390x844), tablet (820x1180) or desktop (1366x900) size, to check how a page you built looks (layout, overflow, mobile)."
		props = `"properties":{"url":{"type":"string","description":"Optional: http(s):// or file:// URL for a one-off server screenshot"},"device":{"type":"string","enum":["phone","tablet","desktop"]},"height":{"type":"integer","description":"Capture height in px to see more of a long page (300-4000)"},"wait_ms":{"type":"integer","description":"How long to let the page run scripts (default 2500)"}}`
	}
	desc += " Only works with models that can see images; if you cannot see the image, say so and stop using this tool."
	return llm.ToolDef{Name: "browser_screenshot", Description: desc, Schema: schema(`{"type":"object",` + props + `}`)}
}

// BrowserToolDefs returns the session tools.
func BrowserToolDefs() []llm.ToolDef {
	ref := `"ref":{"type":"string","description":"Element ref from the latest browser_snapshot, e.g. e12"},"element":{"type":"string","description":"Short human description of the element, for the log"}`
	return []llm.ToolDef{
		{Name: "browser_use", Description: "Choose the browser this chat's browser_* tools drive: \"server\" (headless Chromium on the server, no logins) or \"pc\" (the user's own Chrome on their computer through the sark extension, with their logins and their own internet). Use it when the user asks (\"use my PC Chrome\", \"go back to the server browser\"). Pages and logins do not move between the two.",
			Schema: schema(`{"type":"object","properties":{"browser":{"type":"string","description":"server, pc, or the name of a paired PC"}},"required":["browser"]}`)},
		{Name: "browser_navigate", Description: "Open a URL in the current tab of this chat's browser (a tab is opened when there is none), or go back, forward or reload. The browser stays open between calls: cookies, logins and tabs persist. Returns the page snapshot.",
			Schema: schema(`{"type":"object","properties":{"url":{"type":"string","description":"URL to open, or back / forward / reload"}},"required":["url"]}`)},
		{Name: "browser_snapshot", Description: "Read the current page as an accessibility snapshot: headings, text, links, buttons, inputs, each actionable element with a ref like [ref=e12]. Use the refs with browser_click / browser_type / browser_select / browser_hover. Better than a screenshot for reading and acting.",
			Schema: schema(`{"type":"object","properties":{}}`)},
		{Name: "browser_click", Description: "Click an element by its ref from the latest snapshot. Returns the new snapshot.",
			Schema: schema(`{"type":"object","properties":{` + ref + `,"double_click":{"type":"boolean"},"button":{"type":"string","enum":["left","right","middle"]}},"required":["ref"]}`)},
		{Name: "browser_type", Description: "Type text into an input or text area by ref (its current text is replaced). submit:true presses Enter afterwards. Returns the new snapshot.",
			Schema: schema(`{"type":"object","properties":{` + ref + `,"text":{"type":"string"},"submit":{"type":"boolean"}},"required":["ref","text"]}`)},
		{Name: "browser_select", Description: "Choose option(s) in a dropdown (<select>) by ref, matching option values or visible labels.",
			Schema: schema(`{"type":"object","properties":{` + ref + `,"values":{"type":"array","items":{"type":"string"}}},"required":["ref","values"]}`)},
		{Name: "browser_hover", Description: "Move the mouse over an element by ref (opens hover menus, tooltips).",
			Schema: schema(`{"type":"object","properties":{` + ref + `},"required":["ref"]}`)},
		{Name: "browser_press", Description: "Press a key in the page: Enter, Tab, Escape, Backspace, Delete, ArrowUp/Down/Left/Right, Home, End, PageUp, PageDown, Space, F1-F12, a single character, or with modifiers like Shift+Tab or Control+a.",
			Schema: schema(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`)},
		{Name: "browser_tabs", Description: "List, open, close or switch tabs of this chat's browser. On the user's PC only tabs in the orange \"sark\" tab group are visible and usable.",
			Schema: schema(`{"type":"object","properties":{"action":{"type":"string","enum":["list","new","close","select"]},"tab":{"type":"string","description":"Tab id (close/select)"},"url":{"type":"string","description":"URL for a new tab"}},"required":["action"]}`)},
		{Name: "browser_wait", Description: "Wait for some seconds, for a text to appear, or for a text to disappear in the current page. Returns the snapshot.",
			Schema: schema(`{"type":"object","properties":{"time_sec":{"type":"number","description":"Seconds to wait (alone: max 30; with text: the timeout, default 15)"},"text":{"type":"string"},"text_gone":{"type":"string"}}}`)},
	}
}

// browserAvailable reports what the chat can use: the server browser and/or
// paired devices.
func (a *Agent) browserAvailable(e *runEnv) (server bool, devs []store.Device) {
	server = e.settings.BrowserEnabled && webtool.Find() != ""
	if ds, err := a.st.ListDevices(); err == nil {
		for _, d := range ds {
			if d.Kind == devices.KindChrome {
				devs = append(devs, d)
			}
		}
	}
	return
}

func (a *Agent) browserEnv(e *runEnv) browser.Env {
	env := browser.Env{ChatID: e.chat.ID, ChatTitle: e.chat.Title}
	if r := e.run; r != nil {
		env.Notify = func(s string) { r.emit("notice", s) }
	}
	return env
}

// pickBrowser resolves browser_use's argument.
func (a *Agent) pickBrowser(arg string, devs []store.Device) (browser.Target, error) {
	arg = strings.TrimSpace(arg)
	l := strings.ToLower(arg)
	switch l {
	case "server", "سرور":
		return browser.Target{}, nil
	case "":
		return browser.Target{}, errors.New("say which browser: server or pc")
	}
	if len(devs) == 0 {
		return browser.Target{}, errors.New("no PC is paired yet: the user installs the sark Chrome extension and pairs it in Settings > Browser")
	}
	if strings.HasPrefix(l, "device:") {
		if id, err := strconv.ParseInt(l[7:], 10, 64); err == nil {
			for _, d := range devs {
				if d.ID == id {
					return browser.Target{Device: id}, nil
				}
			}
		}
	}
	for _, d := range devs {
		if strings.EqualFold(d.Name, arg) {
			return browser.Target{Device: d.ID}, nil
		}
	}
	generic := map[string]bool{"pc": true, "my pc": true, "chrome": true, "windows": true, "local": true, "desktop": true, "user": true, "پی‌سی": true, "کروم": true}
	if generic[l] || strings.Contains(l, "chrome") || strings.Contains(l, "pc") {
		var online []store.Device
		for _, d := range devs {
			if a.Devices.Online(d.ID) {
				online = append(online, d)
			}
		}
		switch {
		case len(devs) == 1:
			return browser.Target{Device: devs[0].ID}, nil
		case len(online) == 1:
			return browser.Target{Device: online[0].ID}, nil
		}
	}
	var names []string
	for _, d := range devs {
		st := "offline"
		if a.Devices.Online(d.ID) {
			st = "online"
		}
		names = append(names, fmt.Sprintf("%q (%s)", d.Name, st))
	}
	return browser.Target{}, fmt.Errorf("which PC? paired: %s; pass its name", strings.Join(names, ", "))
}

func (a *Agent) browserTool(ctx context.Context, e *runEnv, name string, args map[string]any) (string, error) {
	server, devs := a.browserAvailable(e)
	s := a.Browsers.Session(e.chat.ID)
	if name == "browser_use" {
		t, err := a.pickBrowser(str(args, "browser"), devs)
		if err != nil {
			return "", err
		}
		if t.Device == 0 && !server {
			return "", errors.New("the server browser is not available (Chromium is off or not installed: Settings > General > Web access)")
		}
		if err := a.Browsers.SetCurrent(e.chat.ID, &t); err != nil {
			return "", err
		}
		label, online := a.Browsers.Describe(t)
		if e.run != nil {
			e.run.emit("browser", map[string]any{"current": t.String(), "label": label, "online": online})
		}
		if t.Device == 0 {
			return "This chat now uses the server's headless Chromium (no logins of the user; the exit-proxy rule applies).", nil
		}
		msg := fmt.Sprintf("This chat now uses the Chrome on the user's PC %q. ", label)
		if !online {
			msg += "It is OFFLINE right now (Chrome closed, PC off or extension disconnected): tell the user; do not use the server browser instead unless they say so."
		} else {
			msg += "It is online. Tabs open in the orange \"sark\" tab group; the user may be asked once on the PC to allow this chat. Pages opened on the server browser are not there: open them again."
		}
		return msg, nil
	}
	t, _, err := a.Browsers.Current(e.chat.ID)
	if err != nil {
		return "", err
	}
	if t.Device == 0 && !t.Ask && !server {
		return "", errors.New("the server browser is not available (Chromium is off or not installed: Settings > General > Web access); if the user has a paired PC, ask whether to use it (browser_use pc)")
	}
	ctx, err = a.webRoute(ctx, e, args) // exit-proxy rule for the server browser
	if err != nil {
		return "", err
	}
	env := a.browserEnv(e)
	var out string
	switch name {
	case "browser_snapshot":
		return s.Snapshot(ctx, env)
	case "browser_navigate":
		out, err = s.Navigate(ctx, env, str(args, "url"))
	case "browser_click":
		btn, _ := args["button"].(string)
		dbl, _ := args["double_click"].(bool)
		out, err = s.Click(ctx, env, str(args, "ref"), browser.ClickOpts{Double: dbl, Button: btn})
	case "browser_type":
		sub, _ := args["submit"].(bool)
		out, err = s.Type(ctx, env, str(args, "ref"), str(args, "text"), sub)
	case "browser_select":
		var vals []string
		if arr, ok := args["values"].([]any); ok {
			for _, v := range arr {
				vals = append(vals, fmt.Sprint(v))
			}
		} else if v := str(args, "values"); v != "" {
			vals = []string{v}
		}
		out, err = s.Select(ctx, env, str(args, "ref"), vals)
	case "browser_press":
		out, err = s.Press(ctx, env, str(args, "key"))
	case "browser_hover":
		out, err = s.Hover(ctx, env, str(args, "ref"))
	case "browser_tabs":
		out, err = s.Tabs(ctx, env, str(args, "action"), str(args, "tab"), str(args, "url"))
	case "browser_wait":
		sec, _ := args["time_sec"].(float64)
		out, err = s.Wait(ctx, env, sec, str(args, "text"), str(args, "text_gone"))
	default:
		return "", fmt.Errorf("unknown browser tool %q", name)
	}
	if err != nil {
		return "", err
	}
	if e.settings.Browser.Screenshots == "always" && name != "browser_tabs" {
		if jpg, _, serr := s.Screenshot(ctx, env); serr == nil && len(jpg) > 0 {
			e.images = []llm.Image{{MIME: "image/jpeg", Data: base64.StdEncoding.EncodeToString(jpg)}}
			out += "\n\n[screenshot attached]"
		}
	}
	return out, nil
}

// sessionScreenshot is browser_screenshot without url.
func (a *Agent) sessionScreenshot(ctx context.Context, e *runEnv, args map[string]any) (string, error) {
	ctx, err := a.webRoute(ctx, e, args)
	if err != nil {
		return "", err
	}
	jpg, desc, err := a.Browsers.Session(e.chat.ID).Screenshot(ctx, a.browserEnv(e))
	if err != nil {
		return "", err
	}
	e.images = []llm.Image{{MIME: "image/jpeg", Data: base64.StdEncoding.EncodeToString(jpg)}}
	return desc, nil
}

// browserPrompt is the system prompt section about the interactive browser.
func (a *Agent) browserPrompt(e *runEnv) string {
	server, devs := a.browserAvailable(e)
	if !server && len(devs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Browser\n")
	b.WriteString("- The browser_* tools (navigate, snapshot, click, type, select, press, hover, tabs, wait, screenshot) drive one persistent browser for this chat: tabs, cookies and logins stay between calls. Open a page with browser_navigate, read it with browser_snapshot, act on elements by their [ref=…]. After an action you get the new snapshot; refs from older snapshots may be stale.\n")
	t, chosen, err := a.Browsers.Current(e.chat.ID)
	cur := "the server's headless Chromium"
	switch {
	case err != nil:
		cur = "unknown (" + err.Error() + ")"
	case t.Ask:
		cur = "not chosen yet: before the first browser action, ask the user whether to use the server browser or their PC's Chrome, then call browser_use"
	case t.Device > 0:
		label, online := a.Browsers.Describe(t)
		st := "offline right now"
		if online {
			st = "online"
		}
		cur = fmt.Sprintf("the user's own Chrome on their PC %q (%s)", label, st)
	}
	if !chosen && !t.Ask {
		cur += " (the default)"
	}
	b.WriteString("- This chat's browser: " + cur + ".\n")
	if len(devs) > 0 {
		var names []string
		for _, d := range devs {
			st := "offline"
			if a.Devices.Online(d.ID) {
				st = "online"
			}
			names = append(names, fmt.Sprintf("%q (%s)", d.Name, st))
		}
		b.WriteString("- Paired PCs with the sark Chrome extension: " + strings.Join(names, ", ") + ".")
		if server {
			b.WriteString(" When the user asks to use their PC / Chrome / Windows browser call browser_use with \"pc\" (or the PC's name); to go back, browser_use \"server\".")
		}
		b.WriteString(" If the PC is offline, say so and wait for the user: never continue on the server browser silently. A page half-done on one browser does not move to the other (separate cookies); open it again there.\n")
		b.WriteString("- On the user's PC you work in their real Chrome with their logins, inside the orange \"sark\" tab group only. Do not buy, pay, send messages or e-mails, post, delete, or change account settings there without asking the user first in chat. Never type a password unless the user gave it to you for that page. Some sites are blocked there by the user (Settings > Browser).\n")
	}
	if !server && len(devs) > 0 {
		b.WriteString("- The server browser is not available, so the browser_* tools only work with a paired PC.\n")
	}
	if e.settings.Browser.Screenshots == "off" {
		b.WriteString("- Screenshots are turned off by the user; use browser_snapshot.\n")
	}
	return b.String()
}

// browserNeedsApproval: typing into a password field asks first (Settings >
// Browser > ask before typing passwords).
func (a *Agent) browserNeedsApproval(e *runEnv, name string, args map[string]any) bool {
	return name == "browser_type" && e.settings.Browser.AskPassword && a.Browsers.IsPasswordRef(e.chat.ID, str(args, "ref"))
}
