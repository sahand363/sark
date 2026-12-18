package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/provprice"

	"github.com/sahand363/sark/internal/agent"
	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/gh"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/webtool"
)

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func notFoundOr500(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		httpError(w, http.StatusNotFound, "not found")
		return
	}
	httpError(w, http.StatusInternalServerError, err.Error())
}

// ---------- settings ----------

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, st)
}

func validMode(m string) bool { return m == "autonomous" || m == "safe" || m == "all" }

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var in store.Settings
	if !readJSON(w, r, &in) {
		return
	}
	if !validMode(in.ApprovalMode) || !validMode(in.RemoteApprovalMode) {
		httpError(w, 400, "approval mode must be autonomous, safe or all")
		return
	}
	switch in.SummarizeLevel {
	case "", "off", "light", "medium", "aggressive", "lean":
	default:
		httpError(w, 400, "invalid summarize level")
		return
	}
	switch in.CostDisplay {
	case "", "toman", "usd", "both", "tokens":
	default:
		httpError(w, 400, "cost display must be toman, usd, both or tokens")
		return
	}
	switch in.Nudge.Mode {
	case "", "off", "auto", "always":
	default:
		httpError(w, 400, "nudge mode must be off, auto or always")
		return
	}
	in.Nudge.Max = min(max(in.Nudge.Max, -1), 20)
	var rules []store.NudgeRule
	for _, nr := range in.Nudge.Rules {
		if nr.Mode != "off" && nr.Mode != "auto" && nr.Mode != "always" {
			continue
		}
		nr.Model, nr.Max = strings.TrimSpace(nr.Model), min(max(nr.Max, 0), 20)
		rules = append(rules, nr)
	}
	in.Nudge.Rules = rules
	in.Context = cleanPrefs(in.Context)
	if in.TraceMaxKB < 0 {
		in.TraceMaxKB = 0
	}
	if in.AgentStyle != "autonomous" {
		in.AgentStyle = "ask"
	}
	dirs := []string{}
	for _, d := range in.AllowedDirs {
		d = trim(d)
		if d == "" {
			continue
		}
		if !filepath.IsAbs(d) {
			httpError(w, 400, "allowed directories must be absolute paths: "+d)
			return
		}
		dirs = append(dirs, filepath.Clean(d))
	}
	in.AllowedDirs = dirs
	if in.DefaultCostCap < 0 {
		in.DefaultCostCap = 0
	}
	if in.ShellTimeoutSec <= 0 {
		in.ShellTimeoutSec = 1800
	}
	if in.MaxSteps <= 0 {
		in.MaxSteps = 100
	}
	if in.MaxOutputTokens <= 0 {
		in.MaxOutputTokens = 8192
	}
	if len(in.FallbackModels) > 10 {
		in.FallbackModels = in.FallbackModels[:10]
	}
	if in.Pricing == nil {
		in.Pricing = store.DefaultPricing()
	}
	if in.UsdTomanRate < 0 {
		in.UsdTomanRate = 0
	}
	in.Context = cleanPrefs(in.Context)
	switch in.MemoryAuto {
	case "off", "ask", "auto":
	default:
		in.MemoryAuto = ""
	}
	// the exit proxy has its own endpoint; never let a stale copy overwrite it
	if cur, err := s.st.GetSettings(); err == nil {
		in.ExitProxy = cur.ExitProxy
		in.Browser = cur.Browser // Settings > Browser saves through /api/browser/prefs
	}
	if err := s.st.SaveSettings(in); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, in)
}

// ---------- providers ----------

func (s *Server) listProviders(w http.ResponseWriter, r *http.Request) {
	ps, err := s.st.ListProviders()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, ps)
}

func (s *Server) saveProvider(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name         string `json:"name"`
		Kind         string `json:"kind"`
		BaseURL      string `json:"base_url"`
		APIKey       string `json:"api_key"`
		ClearKey     bool   `json:"clear_key"`
		DefaultModel string `json:"default_model"`
		PricingURL   string `json:"pricing_url"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	switch in.Kind {
	case llm.KindAnthropic, llm.KindOpenAI, llm.KindOpenAICompat, llm.KindGemini:
	case llm.KindPCNode:
		id, err := node.ParseRef(in.BaseURL)
		if err != nil {
			httpError(w, 400, err.Error())
			return
		}
		if d, err := s.st.GetDevice(id); err != nil || d.Kind != devices.KindNode {
			httpError(w, 400, "pick a paired PC (sark desktop) for this provider")
			return
		}
		in.APIKey, in.ClearKey = "", true // the PC's local server takes no key from here
	case llm.KindOnline: // desktop: a provider of the online panel, used through it
		if s.node == nil || !strings.HasPrefix(in.BaseURL, "server:") {
			httpError(w, 400, "online-server providers come from the sync with the online panel")
			return
		}
		in.APIKey, in.ClearKey = "", true
	default:
		httpError(w, 400, "kind must be anthropic, openai, gemini, openai_compat or pc_node")
		return
	}
	if trim(in.Name) == "" {
		httpError(w, 400, "name is required")
		return
	}
	if in.Kind == llm.KindOpenAICompat && trim(in.BaseURL) == "" {
		httpError(w, 400, "base URL is required for OpenAI-compatible providers")
		return
	}
	p := store.Provider{}
	if id := pathID(r); id != 0 {
		var err error
		if p, err = s.st.GetProvider(id); err != nil {
			notFoundOr500(w, err)
			return
		}
	}
	p.Name, p.Kind, p.BaseURL, p.DefaultModel = trim(in.Name), in.Kind, trim(in.BaseURL), trim(in.DefaultModel)
	p.PricingURL = trim(in.PricingURL)
	if p.PricingURL != "" && !strings.HasPrefix(p.PricingURL, "http://") && !strings.HasPrefix(p.PricingURL, "https://") {
		httpError(w, 400, "pricing URL must start with http:// or https://")
		return
	}
	if in.ClearKey {
		p.APIKeyEnc = ""
	}
	if k := trim(in.APIKey); k != "" {
		enc, err := s.box.Encrypt(k)
		if err != nil {
			httpError(w, 500, err.Error())
			return
		}
		p.APIKeyEnc = enc
	}
	if err := s.st.SaveProvider(&p); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	modelCache.Delete(p.ID)
	p.HasKey = p.APIKeyEnc != ""
	writeJSON(w, p)
}

func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteProvider(pathID(r)); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) providerConfig(id int64) (llm.ProviderConfig, error) {
	p, err := s.st.GetProvider(id)
	if err != nil {
		return llm.ProviderConfig{}, err
	}
	key, err := s.box.Decrypt(p.APIKeyEnc)
	if err != nil {
		return llm.ProviderConfig{}, err
	}
	return llm.ProviderConfig{Kind: p.Kind, BaseURL: p.BaseURL, APIKey: key}, nil
}

type cachedModels struct {
	at    time.Time
	infos []llm.ModelInfo
}

var modelCache sync.Map // provider id -> cachedModels

func (s *Server) testProvider(w http.ResponseWriter, r *http.Request) {
	pc, err := s.providerConfig(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	start := time.Now()
	infos, err := llm.ListModelsDetailed(r.Context(), pc)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	modelCache.Store(pathID(r), cachedModels{time.Now(), infos})
	writeJSON(w, map[string]any{"ok": true, "models": llm.ModelIDs(infos), "latency_ms": time.Since(start).Milliseconds()})
}

// listedModels returns the provider's model list, cached for 10 minutes.
func (s *Server) listedModels(ctx context.Context, id int64, fresh bool) ([]string, error) {
	infos, err := s.listedModelInfos(ctx, id, fresh)
	return llm.ModelIDs(infos), err
}

// listedModelInfos is listedModels with the metadata the provider gave.
func (s *Server) listedModelInfos(ctx context.Context, id int64, fresh bool) ([]llm.ModelInfo, error) {
	if v, ok := modelCache.Load(id); ok && !fresh && time.Since(v.(cachedModels).at) < 10*time.Minute {
		return v.(cachedModels).infos, nil
	}
	pc, err := s.providerConfig(id)
	if err != nil {
		return nil, err
	}
	infos, err := llm.ListModelsDetailed(ctx, pc)
	if err != nil {
		return nil, err
	}
	modelCache.Store(id, cachedModels{time.Now(), infos})
	return infos, nil
}

// providerModels feeds the model dropdowns: the active models when the user
// activated any, otherwise everything the provider lists (?all=1 forces all).
func (s *Server) providerModels(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	states, _ := s.st.ModelStates(id)
	// Offered in dropdowns: active models plus every model that passed its
	// test, working ones first.
	var picked, ok []string
	for m, st := range states {
		if st.Status == "ok" {
			ok = append(ok, m)
		}
		if st.Enabled || st.Status == "ok" {
			picked = append(picked, m)
		}
	}
	rank := func(m string) int {
		st := states[m]
		switch {
		case st.Status == "ok" && st.Enabled:
			return 0
		case st.Status == "ok":
			return 1
		}
		return 2
	}
	sort.Slice(picked, func(i, j int) bool {
		if a, b := rank(picked[i]), rank(picked[j]); a != b {
			return a < b
		}
		return picked[i] < picked[j]
	})
	sort.Strings(ok)
	detail := r.URL.Query().Get("detail") != ""
	reply := func(models []string) {
		if models == nil {
			models = []string{}
		}
		if detail {
			if ok == nil {
				ok = []string{}
			}
			writeJSON(w, map[string]any{"models": models, "ok": ok})
			return
		}
		writeJSON(w, models)
	}
	if len(picked) > 0 && r.URL.Query().Get("all") == "" {
		reply(picked)
		return
	}
	models, err := s.listedModels(r.Context(), id, false)
	if err != nil {
		reply(nil)
		return
	}
	reply(models)
}

// modelRow is one line of the model table: saved state, what the provider
// says about the model, and the price used (provider, pricing table, unknown).
type modelRow struct {
	store.ModelState
	Name         string   `json:"name,omitempty"`
	Input        *float64 `json:"input"`
	Output       *float64 `json:"output"`
	Cached       *float64 `json:"cached"`
	Context      int      `json:"context,omitempty"`
	PriceFrom    string   `json:"price_from"`         // manual (user's exact entry) | url (provider's price list) | provider (/models) | table (prefix match) | unknown
	TomanIn      *float64 `json:"toman_in,omitempty"` // the shop's own Toman prices (price list only)
	TomanOut     *float64 `json:"toman_out,omitempty"`
	PeakIn       *float64 `json:"peak_in,omitempty"` // busy-hour maximum, USD per 1M
	PeakOut      *float64 `json:"peak_out,omitempty"`
	PeakTomanIn  *float64 `json:"peak_toman_in,omitempty"`
	PeakTomanOut *float64 `json:"peak_toman_out,omitempty"`
	Rank         int      `json:"rank,omitempty"`
	Pinned       bool     `json:"pinned,omitempty"`
	Modalities   []string `json:"modalities,omitempty"`
	Tools        *bool    `json:"tools"`
	Reasoning    *bool    `json:"reasoning"`
	Tags         []string `json:"tags"`
}

// buildModelRow merges the provider's metadata, its published price list and
// the pricing table. Price priority: the user's exact entry (M) > the price
// list (P) > prices in /models (P) > pricing-table prefix (T) > unknown.
func buildModelRow(kind string, st store.ModelState, info *llm.ModelInfo, pl *provprice.List, pricing map[string]store.Price) modelRow {
	row := modelRow{ModelState: st, PriceFrom: "unknown"}
	if info != nil {
		row.Name, row.Context, row.Modalities = info.Name, info.Context, info.Modalities
		row.Tools, row.Reasoning = info.Tools, info.Reasoning
	}
	pm, inList := pl.Get(st.Model)
	if inList {
		if row.Name == "" {
			row.Name = pm.Name
		}
		if pm.Context > 0 {
			row.Context = pm.Context
		}
		if pm.Tools != nil {
			row.Tools = pm.Tools
		}
		if pm.Reasoning != nil {
			row.Reasoning = pm.Reasoning
		}
		if pm.Vision != nil {
			row.Modalities = []string{"text"}
			if *pm.Vision {
				row.Modalities = append(row.Modalities, "image")
			}
		}
		row.Rank, row.Pinned = pm.Rank, pm.Pinned
	}
	fp := func(v float64) *float64 { return &v }
	tab, tabOK := agent.LookupPrice(pricing, st.Model)
	switch {
	case agent.IsManualPrice(pricing, st.Model):
		row.Input, row.Output, row.PriceFrom = fp(tab.Input), fp(tab.Output), agent.PriceManual
		if tab.Cached > 0 {
			row.Cached = fp(tab.Cached)
		}
	case inList && pm.USD != nil:
		row.Input, row.Output, row.PriceFrom = fp(pm.USD.Input), fp(pm.USD.Output), agent.PriceURL
		if pm.USD.Cached > 0 {
			row.Cached = fp(pm.USD.Cached)
		}
		if pm.Toman != nil {
			row.TomanIn, row.TomanOut = fp(pm.Toman.Input), fp(pm.Toman.Output)
		}
		if pm.PeakUSD != nil {
			row.PeakIn, row.PeakOut = fp(pm.PeakUSD.Input), fp(pm.PeakUSD.Output)
		}
		if pm.PeakToman != nil {
			row.PeakTomanIn, row.PeakTomanOut = fp(pm.PeakToman.Input), fp(pm.PeakToman.Output)
		}
	case info != nil && info.Input != nil && info.Output != nil:
		row.Input, row.Output, row.Cached, row.PriceFrom = info.Input, info.Output, info.Cached, agent.PriceProvider
	case tabOK:
		row.Input, row.Output, row.PriceFrom = fp(tab.Input), fp(tab.Output), agent.PriceTable
		if tab.Cached > 0 {
			row.Cached = fp(tab.Cached)
		}
	}
	if row.Context == 0 && tabOK {
		row.Context = tab.Context
	}
	guessCaps(kind, &row)
	row.Tags = modelTags(row)
	return row
}

// guessCaps fills tools/reasoning/vision for providers whose lists say
// nothing, from the provider kind and well-known model families.
func guessCaps(kind string, row *modelRow) {
	id := strings.ToLower(row.Model)
	if i := strings.LastIndex(id, "/"); i >= 0 && kind != llm.KindOpenAICompat {
		id = id[i+1:]
	}
	yes, no := true, false
	has := func(ws ...string) bool {
		for _, w := range ws {
			if strings.Contains(id, w) {
				return true
			}
		}
		return false
	}
	if row.Tools == nil {
		switch {
		case kind == llm.KindAnthropic || kind == llm.KindGemini:
			row.Tools = &yes
		case kind == llm.KindOpenAI && has("gpt-4", "gpt-5", "o3", "o4", "o1"):
			row.Tools = &yes
		}
	}
	if row.Reasoning == nil {
		switch {
		case has("thinking", "reason", "-r1", "/r1", "qwq", "deepseek-r"):
			row.Reasoning = &yes
		case kind == llm.KindOpenAI && (strings.HasPrefix(id, "o1") || strings.HasPrefix(id, "o3") || strings.HasPrefix(id, "o4") || strings.HasPrefix(id, "gpt-5")):
			row.Reasoning = &yes
		case kind == llm.KindAnthropic && has("opus-4", "sonnet-4", "haiku-4", "3-7-sonnet"):
			row.Reasoning = &yes
		case kind == llm.KindGemini && has("gemini-2.5", "gemini-3"):
			row.Reasoning = &yes
		case kind == llm.KindAnthropic || kind == llm.KindGemini:
			row.Reasoning = &no
		}
	}
	if len(row.Modalities) == 0 {
		switch {
		case kind == llm.KindAnthropic && has("claude-3", "claude-opus", "claude-sonnet", "claude-haiku"),
			kind == llm.KindGemini && has("gemini"),
			kind == llm.KindOpenAI && has("gpt-4o", "gpt-4.1", "gpt-5", "o3", "o4"),
			has("vision", "-vl", "llava"):
			row.Modalities = []string{"text", "image"}
		}
	}
}

// modelTags are the "Good for" labels.
func modelTags(row modelRow) []string {
	tags := []string{}
	id := strings.ToLower(row.Model)
	if row.Input != nil && row.Output != nil && *row.Input <= 0.5 && *row.Output <= 2 {
		tags = append(tags, "cheap")
	}
	for _, w := range []string{"flash", "mini", "nano", "haiku", "lite", "small", "turbo", "instant", "fast", "8b", "7b", "3b"} {
		if strings.Contains(id, w) {
			tags = append(tags, "fast")
			break
		}
	}
	for _, m := range row.Modalities {
		if m == "image" {
			tags = append(tags, "image")
			break
		}
	}
	if row.Tools != nil && *row.Tools {
		tags = append(tags, "tools")
	}
	if row.Reasoning != nil && *row.Reasoning {
		tags = append(tags, "thinking")
	}
	return tags
}

// modelCards lists every model with its active flag, last test result,
// metadata and price (the model table).
func (s *Server) modelCards(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	prov, err := s.st.GetProvider(id)
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	states, err := s.st.ModelStates(id)
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	set, _ := s.st.GetSettings()
	fresh := r.URL.Query().Get("refresh") != ""
	listed, lerr := s.listedModelInfos(r.Context(), id, fresh)
	pl, perr := s.ag.ProviderPrices(r.Context(), prov, fresh)
	out := []modelRow{}
	seen := map[string]bool{}
	for i := range listed {
		m := listed[i].ID
		if seen[m] {
			continue
		}
		st := states[m]
		st.Model, st.Listed = m, true
		out = append(out, buildModelRow(prov.Kind, st, &listed[i], pl, set.Pricing))
		seen[m] = true
	}
	for m, st := range states { // saved models the provider no longer lists
		if !seen[m] && (st.Enabled || st.Status != "") {
			out = append(out, buildModelRow(prov.Kind, st, nil, pl, set.Pricing))
		}
	}
	res := map[string]any{"models": out}
	if lerr != nil {
		res["error"] = lerr.Error()
	}
	if u, probe := agent.PricingURL(prov); u != "" && (!probe || pl != nil) {
		res["pricing_url"] = u
	}
	if pl != nil {
		res["pricing"] = map[string]any{"fx": pl.FX, "updated": pl.Updated, "fetched": pl.Fetched.Unix(), "provider": prov.Name}
	}
	if perr != nil {
		res["pricing_error"] = perr.Error()
	}
	writeJSON(w, res)
}

// testModel sends a tiny real request to one model and records the result.
func (s *Server) testModel(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	var in struct {
		Model string `json:"model"`
	}
	if !readJSON(w, r, &in) || trim(in.Model) == "" {
		if trim(in.Model) == "" {
			httpError(w, 400, "model is required")
		}
		return
	}
	pc, err := s.providerConfig(id)
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	start := time.Now()
	res, err := llm.Stream(ctx, pc, llm.Request{Model: trim(in.Model), MaxTokens: 64,
		Messages: []llm.Message{{Role: "user", Content: "Reply with just: OK"}}}, nil)
	st := store.ModelState{Model: trim(in.Model), LatencyMS: time.Since(start).Milliseconds(), Tested: time.Now().Unix(), Status: "ok"}
	reply := ""
	if err != nil {
		st.Status, st.Error = "fail", err.Error()
		if len(st.Error) > 500 {
			st.Error = st.Error[:500] + "…"
		}
	} else if res != nil {
		reply = res.Message.Content
	}
	if serr := s.st.SaveModelTest(id, st); serr != nil {
		httpError(w, 500, serr.Error())
		return
	}
	states, _ := s.st.ModelStates(id)
	st.Enabled = states[st.Model].Enabled
	writeJSON(w, map[string]any{"model": st, "reply": reply})
}

// setModelEnabled activates or deactivates one model.
func (s *Server) setModelEnabled(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	var in struct {
		Model   string `json:"model"`
		Enabled bool   `json:"enabled"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if trim(in.Model) == "" {
		httpError(w, 400, "model is required")
		return
	}
	if _, err := s.st.GetProvider(id); err != nil {
		notFoundOr500(w, err)
		return
	}
	if err := s.st.SetModelEnabled(id, trim(in.Model), in.Enabled); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// previewModels lists models for a provider form that may not be saved yet.
// An empty api_key with an id falls back to that provider's saved key.
func (s *Server) previewModels(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      int64  `json:"id"`
		Kind    string `json:"kind"`
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	pc := llm.ProviderConfig{Kind: in.Kind, BaseURL: trim(in.BaseURL), APIKey: trim(in.APIKey)}
	if pc.APIKey == "" && in.ID != 0 {
		if saved, err := s.providerConfig(in.ID); err == nil {
			pc.APIKey = saved.APIKey
		}
	}
	if (pc.Kind == llm.KindOpenAICompat || pc.Kind == llm.KindPCNode) && pc.BaseURL == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "base URL is required"})
		return
	}
	models, err := llm.ListModels(r.Context(), pc)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "models": models})
}

// ---------- servers ----------

func (s *Server) listServers(w http.ResponseWriter, r *http.Request) {
	v, err := s.st.ListServers()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, v)
}

func (s *Server) saveServer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name         string `json:"name"`
		Host         string `json:"host"`
		Port         int    `json:"port"`
		Username     string `json:"username"`
		AuthType     string `json:"auth_type"`
		Password     string `json:"password"`
		PrivateKey   string `json:"private_key"`
		Passphrase   string `json:"passphrase"`
		ResetHostKey bool   `json:"reset_host_key"`
		FullAccess   bool   `json:"full_access"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = trim(in.Name)
	if in.Name == "" || trim(in.Host) == "" || trim(in.Username) == "" {
		httpError(w, 400, "name, host and username are required")
		return
	}
	if strings.ContainsAny(in.Name, " \t\n\"'") {
		httpError(w, 400, "server name must not contain spaces or quotes")
		return
	}
	if in.Name == agent.LocalServerName {
		httpError(w, 400, "\""+agent.LocalServerName+"\" is reserved; turn full access to this server on or off from the server menu (sudo "+app.Name+", item 14)")
		return
	}
	if in.AuthType != "key" {
		in.AuthType = "password"
	}
	if in.Port <= 0 || in.Port > 65535 {
		in.Port = 22
	}
	v := store.Server{}
	if id := pathID(r); id != 0 {
		var err error
		if v, err = s.st.GetServer(id); err != nil {
			notFoundOr500(w, err)
			return
		}
		if v.Name == agent.LocalServerName {
			httpError(w, 400, "this server's entry is managed from the server menu (sudo "+app.Name+", item 14)")
			return
		}
		if v.Host != trim(in.Host) || v.Port != in.Port {
			v.HostKey = ""
		}
	}
	v.Name, v.Host, v.Port, v.Username = in.Name, trim(in.Host), in.Port, trim(in.Username)
	v.FullAccess = in.FullAccess
	authChanged := v.AuthType != in.AuthType
	v.AuthType = in.AuthType
	sec := in.Password
	if in.AuthType == "key" {
		sec = strings.TrimSpace(in.PrivateKey)
		if sec != "" {
			sec += "\n"
		}
	}
	if sec != "" || authChanged {
		enc, err := s.box.Encrypt(sec)
		if err != nil {
			httpError(w, 500, err.Error())
			return
		}
		v.SecretEnc = enc
		pp, _ := s.box.Encrypt(in.Passphrase)
		v.PassphraseEnc = pp
	}
	if v.SecretEnc == "" {
		httpError(w, 400, "a password or private key is required")
		return
	}
	if in.ResetHostKey {
		v.HostKey = ""
	}
	if err := s.st.SaveServer(&v); err != nil {
		httpError(w, 400, err.Error())
		return
	}
	s.ag.Pool.Forget(v.ID)
	writeJSON(w, v)
}

func (s *Server) deleteServer(w http.ResponseWriter, r *http.Request) {
	s.ag.Pool.Forget(pathID(r))
	if err := s.st.DeleteServer(pathID(r)); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) testServer(w http.ResponseWriter, r *http.Request) {
	v, err := s.st.GetServer(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	t, err := s.ag.TargetFor(v)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.ag.Pool.Forget(v.ID)
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	res, err := s.ag.Pool.Exec(ctx, t, "uname -a; whoami", nil, 30*time.Second)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": res.ExitCode == 0, "output": strings.TrimSpace(res.Stdout + res.Stderr)})
}

// ---------- projects ----------

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	v, err := s.st.ListProjects()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, v)
}

func (s *Server) saveProject(w http.ResponseWriter, r *http.Request) {
	var in store.Project
	if !readJSON(w, r, &in) {
		return
	}
	in.ID = pathID(r)
	in.Name = trim(in.Name)
	in.Workdir = trim(in.Workdir)
	if in.GitHubRepo = trim(in.GitHubRepo); in.GitHubRepo != "" {
		slug, err := gh.NormalizeRepo(in.GitHubRepo)
		if err != nil {
			httpError(w, 400, err.Error())
			return
		}
		in.GitHubRepo = slug
	}
	in.GitHubBranch = trim(in.GitHubBranch)
	if in.GitHubMode != "push" {
		in.GitHubMode = "pr"
	}
	if in.Name == "" {
		httpError(w, 400, "name is required")
		return
	}
	if in.Workdir != "" {
		if !filepath.IsAbs(in.Workdir) {
			httpError(w, 400, "working directory must be an absolute path")
			return
		}
		set, _ := s.st.GetSettings()
		ok := false
		for _, d := range agent.EffectiveAllowedDirs(set.AllowedDirs) {
			if c := filepath.Clean(in.Workdir); c == d || strings.HasPrefix(c, d+"/") || d == "/" {
				ok = true
			}
		}
		if !ok {
			httpError(w, 400, "working directory must be inside an allowed directory (see Settings)")
			return
		}
	}
	if err := s.st.SaveProject(&in); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, in)
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteProject(pathID(r)); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// ---------- chats ----------

func (s *Server) listChats(w http.ResponseWriter, r *http.Request) {
	v, err := s.st.ListChats()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, v)
}

func (s *Server) createChat(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProjectID  int64  `json:"project_id"`
		ProviderID int64  `json:"provider_id"`
		Model      string `json:"model"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	set, _ := s.st.GetSettings()
	c := store.Chat{Title: "New chat", ProjectID: in.ProjectID, ProviderID: in.ProviderID, Model: trim(in.Model), CostCap: set.DefaultCostCap}
	if c.ProviderID == 0 {
		c.ProviderID = set.DefaultProviderID
		if c.Model == "" {
			c.Model = set.DefaultModel
		}
	}
	if c.ProviderID == 0 {
		if ps, _ := s.st.ListProviders(); len(ps) > 0 {
			c.ProviderID = ps[0].ID
		}
	}
	if c.Model == "" && c.ProviderID != 0 {
		if p, err := s.st.GetProvider(c.ProviderID); err == nil {
			c.Model = p.DefaultModel
		}
	}
	if err := s.st.CreateChat(&c); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, c)
}

func (s *Server) getChat(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetChat(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	// ?page_size=N: only the last page of messages, with paging info; the
	// client loads older pages from /api/chats/{id}/messages as it scrolls up.
	var msgs []store.StoredMessage
	var page *store.MessagePage
	if ps, _ := strconv.Atoi(r.URL.Query().Get("page_size")); ps > 0 {
		p, err := s.st.MessagePageN(c.ID, 0, clampPage(ps))
		if err != nil {
			httpError(w, 500, err.Error())
			return
		}
		msgs, page = p.Items, &p
		p.Items = nil
	} else {
		var err error
		if msgs, err = s.st.Messages(c.ID, 0); err != nil {
			httpError(w, 500, err.Error())
			return
		}
	}
	run := s.ag.Get(c.ID)
	set, _ := s.st.GetSettings()
	_, priced := agent.LookupPrice(set.Pricing, c.Model)
	pid := c.ProviderID
	if pid == 0 {
		pid = set.DefaultProviderID
	}
	if prov, err := s.st.GetProvider(pid); err == nil && c.Model != "" {
		_, _, priced = s.ag.PriceFor(r.Context(), prov, set.Pricing, c.Model)
	}
	out := map[string]any{"chat": c, "messages": msgs, "running": run != nil && !run.Finished(), "priced": priced,
		"plan": s.ag.Plan(c.ID), "undo_turns": s.ag.UndoTurns(c.ID)}
	if page != nil {
		out["msg_page"] = page
	}
	writeJSON(w, out)
}

func clampPage(n int) int {
	switch {
	case n <= 0:
		return 50
	case n > 500:
		return 500
	}
	return n
}

// chatMessages: GET /api/chats/{id}/messages?page=N&size=M — one fixed page
// of a chat's messages (page 1 = oldest; no page = the last one).
func (s *Server) chatMessages(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetChat(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	q := r.URL.Query()
	n, _ := strconv.Atoi(q.Get("page"))
	size, _ := strconv.Atoi(q.Get("size"))
	p, err := s.st.MessagePageN(c.ID, n, clampPage(size))
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, p)
}

func (s *Server) updateChat(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetChat(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	var in struct {
		Title      *string  `json:"title"`
		ProjectID  *int64   `json:"project_id"`
		ProviderID *int64   `json:"provider_id"`
		Model      *string  `json:"model"`
		CostCap    *float64 `json:"cost_cap"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Title != nil && trim(*in.Title) != "" {
		c.Title = trim(*in.Title)
	}
	if in.ProjectID != nil {
		c.ProjectID = *in.ProjectID
	}
	if in.ProviderID != nil {
		c.ProviderID = *in.ProviderID
	}
	if in.Model != nil {
		c.Model = trim(*in.Model)
	}
	if in.CostCap != nil && *in.CostCap >= 0 {
		c.CostCap = *in.CostCap
	}
	if err := s.st.UpdateChatMeta(c); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, c)
}

func (s *Server) deleteChat(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	s.ag.Stop(id)
	s.ag.Browsers.Forget(id)
	if err := s.st.DeleteChat(id); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) startRun(w http.ResponseWriter, id int64, text string, images ...llm.Image) {
	if _, err := s.st.GetChat(id); err != nil {
		notFoundOr500(w, err)
		return
	}
	queued, err := s.ag.Send(id, text, images...)
	if err != nil {
		code := 500
		if errors.Is(err, agent.ErrBusy) {
			code = http.StatusConflict
		}
		httpError(w, code, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true, "queued": queued})
}

func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text  string `json:"text"`
		Files []struct {
			Name string `json:"name"`
			MIME string `json:"mime"`
			Data string `json:"data"` // base64
		} `json:"files"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 40<<20)).Decode(&in); err != nil {
		httpError(w, 400, "invalid JSON (attachments are limited to about 25 MB in total): "+err.Error())
		return
	}
	if len(in.Files) > 10 {
		httpError(w, 400, "at most 10 attachments per message")
		return
	}
	var images []llm.Image
	var texts strings.Builder
	for _, f := range in.Files {
		raw, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil {
			httpError(w, 400, "bad attachment "+f.Name)
			return
		}
		switch {
		case f.MIME == "image/png" || f.MIME == "image/jpeg" || f.MIME == "image/webp" || f.MIME == "image/gif":
			if len(raw) > 5<<20 {
				httpError(w, 400, f.Name+" is larger than 5 MB")
				return
			}
			images = append(images, llm.Image{MIME: f.MIME, Data: f.Data})
		case utf8.Valid(raw) && !bytes.ContainsRune(raw, 0):
			if len(raw) > 300<<10 {
				httpError(w, 400, f.Name+" is larger than 300 KB; put it in the project folder instead")
				return
			}
			fmt.Fprintf(&texts, "\n\n[Attached file: %s]\n```\n%s\n```", f.Name, strings.TrimRight(string(raw), "\n"))
		default:
			httpError(w, 400, f.Name+": only images and text/code files can be attached")
			return
		}
	}
	text := in.Text + texts.String()
	if trim(text) == "" && len(images) == 0 {
		httpError(w, 400, "empty message")
		return
	}
	if trim(in.Text) == "" && len(images) > 0 && texts.Len() == 0 {
		text = "(image attached)"
	}
	s.startRun(w, pathID(r), text, images...)
}

func (s *Server) resumeChat(w http.ResponseWriter, r *http.Request) {
	s.startRun(w, pathID(r), "")
}

// undoChat restores files the agent changed from a user message on.
func (s *Server) undoChat(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From int64 `json:"from"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.From == 0 {
		httpError(w, 400, "from (user message id) is required")
		return
	}
	files, err := s.ag.Undo(pathID(r), in.From)
	if err != nil && len(files) == 0 {
		httpError(w, 409, err.Error())
		return
	}
	res := map[string]any{"files": files}
	if err != nil {
		res["error"] = err.Error()
	}
	writeJSON(w, res)
}

func (s *Server) stopChat(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]bool{"ok": s.ag.Stop(pathID(r))})
}

func (s *Server) pauseChat(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]bool{"ok": s.ag.Pause(pathID(r))})
}

// interruptChat cancels only the step (tool call) that is running, so the
// agent reads the user's new message right away.
func (s *Server) interruptChat(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]bool{"ok": s.ag.Interrupt(pathID(r))})
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CallID   string `json:"call_id"`
		Approved bool   `json:"approved"`
		All      bool   `json:"all"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.All {
		writeJSON(w, map[string]bool{"ok": s.ag.ApproveAll(pathID(r))})
		return
	}
	writeJSON(w, map[string]bool{"ok": s.ag.Approve(pathID(r), in.CallID, in.Approved)})
}

// stream is the SSE endpoint. It replays the current run's events, then
// follows live, with keepalive comments so proxies never time out.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(e agent.Event) error {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return err
		}
		return rc.Flush()
	}
	run := s.ag.Get(id)
	if run == nil {
		state := "idle"
		if c, err := s.st.GetChat(id); err == nil {
			state = c.State
		}
		_ = send(agent.Event{Type: "end", Data: map[string]string{"state": state}})
		return
	}
	replay, ch := run.Subscribe()
	for _, e := range replay {
		if send(e) != nil {
			if ch != nil {
				run.Unsubscribe(ch)
			}
			return
		}
	}
	if ch == nil {
		return
	}
	defer run.Unsubscribe(ch)
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			if send(e) != nil {
				return
			}
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		}
	}
}

// traces serves Behind the scenes.
//
//	?after=ID            records after ID (up to 500), oldest first — the old live form
//	?page=N&size=M       fixed page N of M records (page 1 = oldest; page=0 or
//	                     past the end = the last page) with total and pages
//	?msg_id=ID&size=M    the page where the turn that produced message ID starts
//	                     (chat_id only), with focus_id naming its first record
func (s *Server) traces(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var ids []int64
	if v := q.Get("chat_id"); v != "" {
		id, _ := strconv.ParseInt(v, 10, 64)
		ids = append(ids, id)
	} else if v := q.Get("project_id"); v != "" {
		pid, _ := strconv.ParseInt(v, 10, 64)
		chats, _ := s.st.ListChats()
		for _, c := range chats {
			if c.ProjectID == pid {
				ids = append(ids, c.ID)
			}
		}
	}
	if q.Has("page") || q.Has("msg_id") {
		size, _ := strconv.Atoi(q.Get("size"))
		size = clampPage(size)
		var p store.TracePage
		var err error
		if mid, _ := strconv.ParseInt(q.Get("msg_id"), 10, 64); mid > 0 && len(ids) == 1 {
			var first int64
			if first, err = s.st.FirstTraceOfTurn(ids[0], mid); err == nil {
				if first > 0 {
					p, err = s.st.TracePageAt(ids, first, size)
				} else {
					p, err = s.st.TracePageN(ids, 0, size)
				}
			}
		} else {
			n, _ := strconv.Atoi(q.Get("page"))
			p, err = s.st.TracePageN(ids, n, size)
		}
		if err != nil {
			httpError(w, 500, err.Error())
			return
		}
		// running total for the top of the panel: the chats' header totals
		var tin, tout int64
		var cost float64
		for _, id := range ids {
			if c, err := s.st.GetChat(id); err == nil {
				tin, tout, cost = tin+c.TokensIn, tout+c.TokensOut, cost+c.Cost
			}
		}
		writeJSON(w, struct {
			store.TracePage
			Totals map[string]any `json:"totals"`
		}{p, map[string]any{"input": tin, "output": tout, "cost": cost}})
		return
	}
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	t, err := s.st.Traces(ids, after, 500)
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, t)
}

// hostInfo explains where the agent works on this machine and what it may do.
func (s *Server) hostInfo(w http.ResponseWriter, r *http.Request) {
	set, _ := s.st.GetSettings()
	out := map[string]any{
		"workspace":     agent.DefaultWorkspace(),
		"allowed_dirs":  agent.EffectiveAllowedDirs(set.AllowedDirs),
		"data_dir":      app.DataDir(),
		"config_dir":    app.ConfigDir(),
		"sandbox":       agent.SandboxAvailable(),
		"sandbox_note":  agent.SandboxWarning(),
		"approval_mode": set.ApprovalMode,
		"is_root":       os.Geteuid() == 0,
	}
	if u, err := user.Current(); err == nil {
		out["user"], out["uid"], out["home"] = u.Username, u.Uid, u.HomeDir
		var groups []string
		if ids, err := u.GroupIds(); err == nil {
			for _, id := range ids {
				if g, err := user.LookupGroupId(id); err == nil {
					groups = append(groups, g.Name)
				}
			}
		}
		out["groups"] = groups
	}
	if h, err := os.Hostname(); err == nil {
		out["hostname"] = h
	}
	writeJSON(w, out)
}

// applyDefaultModel sets the default provider/model and, optionally, moves
// every chat that is not running onto it.
func (s *Server) applyDefaultModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProviderID int64  `json:"provider_id"`
		Model      string `json:"model"`
		AllChats   bool   `json:"all_chats"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Model = trim(in.Model)
	if _, err := s.st.GetProvider(in.ProviderID); err != nil {
		httpError(w, 400, "unknown provider")
		return
	}
	if in.Model == "" {
		httpError(w, 400, "model is required")
		return
	}
	set, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	set.DefaultProviderID, set.DefaultModel = in.ProviderID, in.Model
	if err := s.st.SaveSettings(set); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	var n int64
	if in.AllChats {
		if n, err = s.st.SetModelForAllChats(in.ProviderID, in.Model); err != nil {
			httpError(w, 500, err.Error())
			return
		}
	}
	writeJSON(w, map[string]any{"ok": true, "chats_updated": n})
}

// ---------- GitHub ----------

func (s *Server) githubStatus(w http.ResponseWriter, r *http.Request) {
	tok, err := s.ag.GitHubToken()
	if err != nil {
		writeJSON(w, map[string]any{"connected": false, "error": err.Error()})
		return
	}
	out := map[string]any{"connected": tok != ""}
	if tok != "" && r.URL.Query().Get("check") == "1" {
		if login, err := gh.TokenInfo(r.Context(), tok); err != nil {
			out["error"] = err.Error()
		} else {
			out["login"] = login
		}
	}
	writeJSON(w, out)
}

func (s *Server) putGitHubToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Token = trim(in.Token)
	login := ""
	if in.Token != "" {
		l, err := gh.TokenInfo(r.Context(), in.Token)
		if err != nil {
			httpError(w, 400, "token check failed: "+err.Error())
			return
		}
		login = l
	}
	if err := s.ag.SetGitHubToken(in.Token); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "connected": in.Token != "", "login": login})
}

// testProjectGitHub checks that the saved token can reach the project's repository.
func (s *Server) testProjectGitHub(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProject(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	if p.GitHubRepo == "" {
		httpError(w, 400, "this project has no GitHub repository")
		return
	}
	tok, err := s.ag.GitHubToken()
	if err != nil || tok == "" {
		httpError(w, 400, "add a GitHub token in Settings > GitHub first")
		return
	}
	ri, err := gh.GetRepo(r.Context(), tok, p.GitHubRepo)
	if err != nil {
		httpError(w, 400, err.Error())
		return
	}
	dir := p.Workdir
	if dir == "" {
		dir = agent.RepoDir(p.GitHubRepo)
	}
	writeJSON(w, map[string]any{"ok": true, "repo": ri.FullName, "default_branch": ri.DefaultBranch, "private": ri.Private, "can_push": ri.Permissions.Push, "checkout": dir})
}

// ---------- memory ----------

func (s *Server) listMemories(w http.ResponseWriter, r *http.Request) {
	v, err := s.st.ListMemories()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, v)
}

func (s *Server) saveMemory(w http.ResponseWriter, r *http.Request) {
	var in store.Memory
	if !readJSON(w, r, &in) {
		return
	}
	in.ID = pathID(r)
	if in.Text = trim(in.Text); in.Text == "" {
		httpError(w, 400, "text is required")
		return
	}
	if err := s.st.SaveMemory(&in); err != nil {
		notFoundOr500(w, err)
		return
	}
	writeJSON(w, in)
}

func (s *Server) deleteMemory(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteMemory(pathID(r)); err != nil {
		notFoundOr500(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) deleteAllMemories(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteAllMemories(); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// ---------- browser ----------

func (s *Server) browserStatus(w http.ResponseWriter, r *http.Request) {
	set, _ := s.st.GetSettings()
	writeJSON(w, map[string]any{
		"enabled":    set.BrowserEnabled,
		"path":       webtool.Find(),
		"unit_ready": webtool.UnitsReady(),
		"status":     webtool.ReadStatus(),
	})
}

func (s *Server) browserAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Action string `json:"action"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := webtool.RequestJob(in.Action); err != nil {
		httpError(w, 400, err.Error())
		return
	}
	s.browserStatus(w, r)
}

// ---------- Telegram ----------

func (s *Server) telegramStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.tg.Status())
}

func (s *Server) putTelegram(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token  *string `json:"token"`
		Notify *bool   `json:"notify"`
		Proxy  *string `json:"proxy"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Proxy != nil {
		if err := s.tg.SetProxy(*in.Proxy); err != nil {
			httpError(w, 400, err.Error())
			return
		}
		s.pb.Start()
	}
	if in.Token != nil {
		if err := s.tg.SetToken(r.Context(), *in.Token); err != nil {
			httpError(w, 400, err.Error())
			return
		}
	}
	if in.Notify != nil {
		if err := s.tg.SetNotify(*in.Notify); err != nil {
			httpError(w, 500, err.Error())
			return
		}
	}
	// give the poller a moment to connect so the status is meaningful
	for i := 0; i < 20 && in.Token != nil && *in.Token != "" && !s.tg.Status().Connected; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	writeJSON(w, s.tg.Status())
}

func (s *Server) unpairTelegram(w http.ResponseWriter, r *http.Request) {
	if err := s.tg.Unpair(); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, s.tg.Status())
}
