package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sahand363/sark/extension"
	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/browser"
	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/syncer"
	"github.com/sahand363/sark/internal/webtool"
)

// Settings > Browser: paired devices, the pairing code, browser preferences,
// the extension download, and each chat's browser choice.

type deviceView struct {
	store.Device
	devices.Status
	Sync *syncer.DevSync `json:"sync,omitempty"` // PCs: last sync, online models used
}

func (s *Server) deviceViews() ([]deviceView, error) {
	ds, err := s.st.ListDevices()
	if err != nil {
		return nil, err
	}
	out := make([]deviceView, 0, len(ds))
	for _, d := range ds {
		v := deviceView{Device: d, Status: s.ag.Devices.Status(d.ID)}
		if d.Kind == devices.KindNode && s.sync != nil {
			if ds := s.sync.DeviceSync(d.ID); ds.At != 0 || ds.Calls != 0 {
				v.Sync = &ds
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	ds, err := s.deviceViews()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	code, exp := s.ag.Devices.Pair.Active()
	res := map[string]any{"devices": ds, "pair_code": code, "paused_sec": int(s.ag.Devices.Pair.Paused().Seconds())}
	if code != "" {
		res["pair_expires"] = exp.Unix()
	}
	writeJSON(w, res)
}

func (s *Server) newPairCode(w http.ResponseWriter, r *http.Request) {
	if d := s.ag.Devices.Pair.Paused(); d > 0 {
		httpError(w, 429, "pairing is paused for "+d.Round(time.Minute).String()+" after too many wrong codes")
		return
	}
	code, exp := s.ag.Devices.Pair.NewCode()
	writeJSON(w, map[string]any{"code": code, "expires": exp.Unix()})
}

func (s *Server) cancelPairCode(w http.ResponseWriter, r *http.Request) {
	s.ag.Devices.Pair.Cancel()
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) updateDevice(w http.ResponseWriter, r *http.Request) {
	d, err := s.st.GetDevice(pathID(r))
	if err != nil {
		notFoundOr500(w, err)
		return
	}
	var in struct {
		Name     *string `json:"name"`
		AskFirst *bool   `json:"ask_first"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Name != nil {
		n := strings.Join(strings.Fields(*in.Name), " ")
		if n == "" || len([]rune(n)) > 60 {
			httpError(w, 400, "name must be 1-60 characters")
			return
		}
		d.Name = n
	}
	if in.AskFirst != nil {
		d.AskFirst = *in.AskFirst
	}
	if err := s.st.UpdateDevice(d); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, d)
}

func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	if _, err := s.st.GetDevice(id); err != nil {
		notFoundOr500(w, err)
		return
	}
	if err := s.st.DeleteDevice(id); err != nil { // token stops working at once
		httpError(w, 500, err.Error())
		return
	}
	s.ag.Devices.Disconnect(id, "revoked")
	s.ag.Browsers.ForgetDevice(id)
	set, _ := s.st.GetSettings()
	if set.Browser.Default == "device:"+strconv.FormatInt(id, 10) {
		set.Browser.Default = "server"
		set.Browser.Set = true
		_ = s.st.SaveSettings(set)
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) getBrowserPrefs(w http.ResponseWriter, r *http.Request) {
	set, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"prefs": set.Browser, "default_deny": store.DefaultBrowserDeny(), "server_available": set.BrowserEnabled && webtool.Find() != ""})
}

func (s *Server) putBrowserPrefs(w http.ResponseWriter, r *http.Request) {
	var in store.BrowserPrefs
	if !readJSON(w, r, &in) {
		return
	}
	if _, err := browser.ParseTarget(in.Default); err != nil {
		httpError(w, 400, err.Error())
		return
	}
	if t, _ := browser.ParseTarget(in.Default); t.Device > 0 {
		if _, err := s.st.GetDevice(t.Device); err != nil {
			httpError(w, 400, "that device is not paired")
			return
		}
	}
	switch in.Screenshots {
	case "off", "on", "always":
	default:
		httpError(w, 400, "screenshots must be off, on or always")
		return
	}
	in.Deny = webtool.NormalizeDomains(in.Deny)
	if m := in.ReleaseAfterMin; m != nil && (*m < 0 || *m > 1440) {
		httpError(w, 400, "release after must be 0 (never) to 1440 minutes")
		return
	}
	if in.ActionSnapMax != 0 {
		in.ActionSnapMax = min(max(in.ActionSnapMax, 1000), 200_000)
	}
	if in.FullSnapMax != 0 {
		in.FullSnapMax = min(max(in.FullSnapMax, 1000), 400_000)
	}
	in.DiffMaxPct = min(max(in.DiffMaxPct, -1), 100)
	in.Set = true
	set, err := s.st.GetSettings()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	set.Browser = in
	if err := s.st.SaveSettings(set); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	s.ag.Devices.PushConfig() // the extension enforces the deny list too
	writeJSON(w, map[string]any{"prefs": in})
}

func (s *Server) extensionZip(w http.ResponseWriter, r *http.Request) {
	b, err := extension.Zip()
	if err != nil {
		httpError(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+app.Name+`-chrome-extension-`+strings.TrimPrefix(app.Version, "v")+`.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// chatBrowser reports which browser a chat uses and what it could switch to.
func (s *Server) chatBrowser(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	if _, err := s.st.GetChat(id); err != nil {
		notFoundOr500(w, err)
		return
	}
	t, chosen, err := s.ag.Browsers.Current(id)
	if err != nil {
		t = browser.Target{}
	}
	label, online := s.ag.Browsers.Describe(t)
	ds, _ := s.deviceViews()
	set, _ := s.st.GetSettings()
	writeJSON(w, map[string]any{"current": t.String(), "label": label, "online": online, "chosen": chosen,
		"devices": ds, "server_available": set.BrowserEnabled && webtool.Find() != ""})
}

func (s *Server) setChatBrowser(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	if _, err := s.st.GetChat(id); err != nil {
		notFoundOr500(w, err)
		return
	}
	var in struct {
		Browser string `json:"browser"` // "" = back to the default
	}
	if !readJSON(w, r, &in) {
		return
	}
	var tp *browser.Target
	if in.Browser != "" {
		t, err := browser.ParseTarget(in.Browser)
		if err != nil || t.Ask {
			httpError(w, 400, "browser must be server or device:<id>")
			return
		}
		tp = &t
	}
	if err := s.ag.Browsers.SetCurrent(id, tp); err != nil {
		httpError(w, 400, err.Error())
		return
	}
	s.chatBrowser(w, r)
}
