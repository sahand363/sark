package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/store"
	"github.com/sahand363/sark/internal/syncer"
)

// Sync between sark desktop and the online panel. The online panel answers
// its paired PCs (syncer.Server); the desktop panel runs syncer.Engine and
// shows it in Settings > Online server.

func (s *Server) initSyncServer() {
	s.sync = &syncer.Server{St: s.st, Box: s.box,
		Running: func(id int64) bool { r := s.ag.Get(id); return r != nil && !r.Finished() },
		PriceFor: func(ctx context.Context, p store.Provider, model string) (store.Price, bool) {
			set, _ := s.st.GetSettings()
			pr, _, ok := s.ag.PriceFor(ctx, p, set.Pricing, model)
			return pr, ok
		},
		ListModels: func(ctx context.Context, id int64) ([]llm.ModelInfo, error) {
			return s.listedModelInfos(ctx, id, false)
		},
	}
	h := s.ag.Devices
	h.Handle, h.ServerMethods = s.sync.Handle, syncer.Methods()
	prev := h.OnEvent
	h.OnEvent = func(id int64, ev string, data json.RawMessage) {
		if ev == "disconnected" {
			s.sync.DeviceGone(id)
		}
		if prev != nil {
			prev(id, ev, data)
		}
	}
	s.ag.BeforeRun = s.sync.CheckRun
}

type syncView struct {
	Prefs  syncer.Prefs  `json:"prefs"`
	Status syncer.Status `json:"status"`
}

func (s *Server) getSync(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, syncView{s.eng.Prefs(), s.eng.Status()})
}

func (s *Server) putSync(w http.ResponseWriter, r *http.Request) {
	var in syncer.Prefs
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.eng.SetPrefs(in); err != nil {
		httpError(w, 500, err.Error())
		return
	}
	writeJSON(w, syncView{s.eng.Prefs(), s.eng.Status()})
}

// syncNow runs one round and answers with the result.
func (s *Server) syncNow(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	err := s.eng.Round(ctx)
	v := map[string]any{"prefs": s.eng.Prefs(), "status": s.eng.Status()}
	if err != nil {
		v["error"] = err.Error()
	}
	writeJSON(w, v)
}
