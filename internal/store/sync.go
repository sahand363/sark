package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Sync between sark desktop and the online panel (since 0.4.0).
//
// Every synced row has a stable uuid. SQLite triggers record each change in
// sync_changes (one row per entity, re-numbered on every change, so a
// per-kind cursor "seq > n" finds everything changed since n) and every
// delete in sync_tombstones. The triggers make every write path of the app
// syncable without touching it. Changes applied from the other side are
// tagged with an origin so they are not sent back.
//
// Kinds, in apply order: provider, model, project, chat, msg, settings.

// Sync kinds.
const (
	SyncProvider = "provider"
	SyncModel    = "model"
	SyncProject  = "project"
	SyncChat     = "chat"
	SyncMsg      = "msg"
	SyncSettings = "settings"
)

// SyncKinds is the apply order (references point backwards).
var SyncKinds = []string{SyncProvider, SyncModel, SyncProject, SyncChat, SyncMsg, SyncSettings}

const sqlNowMS = `CAST((julianday('now')-2440587.5)*86400000 AS INTEGER)`

const sqlUUID = `(lower(hex(randomblob(4)))||'-'||lower(hex(randomblob(2)))||'-4'||substr(lower(hex(randomblob(2))),2)||'-'||` +
	`substr('89ab',1+(abs(random())%4),1)||substr(lower(hex(randomblob(2))),2)||'-'||lower(hex(randomblob(6))))`

const syncSchema = `
CREATE TABLE IF NOT EXISTS sync_changes (seq INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL, key TEXT NOT NULL,
  origin TEXT NOT NULL DEFAULT '', UNIQUE(kind,key));
CREATE INDEX IF NOT EXISTS sync_changes_kind ON sync_changes(kind, seq);
CREATE TABLE IF NOT EXISTS sync_meta (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
INSERT OR IGNORE INTO sync_meta(key,value) VALUES('settings_at',1000);
CREATE TABLE IF NOT EXISTS sync_tombstones (kind TEXT NOT NULL, uuid TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY(kind,uuid));
CREATE INDEX IF NOT EXISTS chats_uuid ON chats(uuid);
CREATE INDEX IF NOT EXISTS messages_uuid ON messages(uuid);
CREATE INDEX IF NOT EXISTS projects_uuid ON projects(uuid);
CREATE INDEX IF NOT EXISTS providers_uuid ON providers(uuid);

CREATE TRIGGER IF NOT EXISTS sync_chats_ins AFTER INSERT ON chats BEGIN
  UPDATE chats SET uuid=CASE WHEN NEW.uuid='' THEN ` + sqlUUID + ` ELSE NEW.uuid END,
    updated_at=CASE WHEN NEW.updated_at=0 THEN ` + sqlNowMS + ` ELSE NEW.updated_at END WHERE id=NEW.id;
  DELETE FROM sync_changes WHERE kind='chat' AND key=(SELECT uuid FROM chats WHERE id=NEW.id);
  INSERT INTO sync_changes(kind,key) SELECT 'chat',uuid FROM chats WHERE id=NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS sync_chats_meta AFTER UPDATE OF title,project_id,provider_id,model,cost_cap ON chats
  WHEN NEW.updated_at=OLD.updated_at AND (NEW.title IS NOT OLD.title OR NEW.project_id IS NOT OLD.project_id OR
    NEW.provider_id IS NOT OLD.provider_id OR NEW.model IS NOT OLD.model OR NEW.cost_cap IS NOT OLD.cost_cap) BEGIN
  UPDATE chats SET updated_at=` + sqlNowMS + ` WHERE id=NEW.id;
  DELETE FROM sync_changes WHERE kind='chat' AND key=NEW.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('chat',NEW.uuid);
END;
CREATE TRIGGER IF NOT EXISTS sync_chats_ctx AFTER UPDATE OF ctx,keynotes ON chats
  WHEN NEW.updated_at=OLD.updated_at AND (NEW.ctx IS NOT OLD.ctx OR NEW.keynotes IS NOT OLD.keynotes) BEGIN
  UPDATE chats SET updated_at=` + sqlNowMS + ` WHERE id=NEW.id;
  DELETE FROM sync_changes WHERE kind='chat' AND key=NEW.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('chat',NEW.uuid);
END;
CREATE TRIGGER IF NOT EXISTS sync_chats_cost AFTER UPDATE OF cost,tokens_in,tokens_out ON chats
  WHEN NEW.cost IS NOT OLD.cost OR NEW.tokens_in IS NOT OLD.tokens_in OR NEW.tokens_out IS NOT OLD.tokens_out BEGIN
  DELETE FROM sync_changes WHERE kind='chat' AND key=NEW.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('chat',NEW.uuid);
END;
CREATE TRIGGER IF NOT EXISTS sync_chats_del AFTER DELETE ON chats WHEN OLD.uuid<>'' BEGIN
  DELETE FROM sync_tombstones WHERE kind='chat' AND uuid=OLD.uuid;
  INSERT INTO sync_tombstones(kind,uuid,at) VALUES('chat',OLD.uuid,` + sqlNowMS + `);
  DELETE FROM sync_changes WHERE kind='chat' AND key=OLD.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('chat',OLD.uuid);
END;

CREATE TRIGGER IF NOT EXISTS sync_messages_ins AFTER INSERT ON messages BEGIN
  UPDATE messages SET uuid=` + sqlUUID + ` WHERE id=NEW.id AND uuid='';
  DELETE FROM sync_changes WHERE kind='msg' AND key=(SELECT uuid FROM messages WHERE id=NEW.id);
  INSERT INTO sync_changes(kind,key) SELECT 'msg',uuid FROM messages WHERE id=NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS sync_messages_del AFTER DELETE ON messages WHEN OLD.uuid<>'' BEGIN
  DELETE FROM sync_tombstones WHERE kind='msg' AND uuid=OLD.uuid;
  INSERT INTO sync_tombstones(kind,uuid,at) VALUES('msg',OLD.uuid,` + sqlNowMS + `);
  DELETE FROM sync_changes WHERE kind='msg' AND key=OLD.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('msg',OLD.uuid);
END;

CREATE TRIGGER IF NOT EXISTS sync_projects_ins AFTER INSERT ON projects BEGIN
  UPDATE projects SET uuid=CASE WHEN NEW.uuid='' THEN ` + sqlUUID + ` ELSE NEW.uuid END,
    updated_at=CASE WHEN NEW.updated_at=0 THEN ` + sqlNowMS + ` ELSE NEW.updated_at END WHERE id=NEW.id;
  DELETE FROM sync_changes WHERE kind='project' AND key=(SELECT uuid FROM projects WHERE id=NEW.id);
  INSERT INTO sync_changes(kind,key) SELECT 'project',uuid FROM projects WHERE id=NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS sync_projects_upd AFTER UPDATE OF name,instructions,github_repo,github_branch,github_mode ON projects
  WHEN NEW.updated_at=OLD.updated_at BEGIN
  UPDATE projects SET updated_at=` + sqlNowMS + ` WHERE id=NEW.id;
  DELETE FROM sync_changes WHERE kind='project' AND key=NEW.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('project',NEW.uuid);
END;
CREATE TRIGGER IF NOT EXISTS sync_projects_del AFTER DELETE ON projects WHEN OLD.uuid<>'' BEGIN
  DELETE FROM sync_tombstones WHERE kind='project' AND uuid=OLD.uuid;
  INSERT INTO sync_tombstones(kind,uuid,at) VALUES('project',OLD.uuid,` + sqlNowMS + `);
  DELETE FROM sync_changes WHERE kind='project' AND key=OLD.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('project',OLD.uuid);
END;

CREATE TRIGGER IF NOT EXISTS sync_providers_ins AFTER INSERT ON providers BEGIN
  UPDATE providers SET uuid=CASE WHEN NEW.uuid='' THEN ` + sqlUUID + ` ELSE NEW.uuid END,
    updated_at=CASE WHEN NEW.updated_at=0 THEN ` + sqlNowMS + ` ELSE NEW.updated_at END WHERE id=NEW.id;
  DELETE FROM sync_changes WHERE kind='provider' AND key=(SELECT uuid FROM providers WHERE id=NEW.id);
  INSERT INTO sync_changes(kind,key) SELECT 'provider',uuid FROM providers WHERE id=NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS sync_providers_upd AFTER UPDATE OF name,kind,base_url,api_key_enc,default_model,pricing_url ON providers
  WHEN NEW.updated_at=OLD.updated_at AND (NEW.name IS NOT OLD.name OR NEW.kind IS NOT OLD.kind OR NEW.base_url IS NOT OLD.base_url OR
    NEW.api_key_enc IS NOT OLD.api_key_enc OR NEW.default_model IS NOT OLD.default_model OR NEW.pricing_url IS NOT OLD.pricing_url) BEGIN
  UPDATE providers SET updated_at=` + sqlNowMS + ` WHERE id=NEW.id;
  DELETE FROM sync_changes WHERE kind='provider' AND key=NEW.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('provider',NEW.uuid);
END;
CREATE TRIGGER IF NOT EXISTS sync_providers_del AFTER DELETE ON providers WHEN OLD.uuid<>'' BEGIN
  DELETE FROM sync_tombstones WHERE kind='provider' AND uuid=OLD.uuid;
  INSERT INTO sync_tombstones(kind,uuid,at) VALUES('provider',OLD.uuid,` + sqlNowMS + `);
  DELETE FROM sync_changes WHERE kind='provider' AND key=OLD.uuid;
  INSERT INTO sync_changes(kind,key) VALUES('provider',OLD.uuid);
END;

CREATE TRIGGER IF NOT EXISTS sync_models_ins AFTER INSERT ON provider_models BEGIN
  UPDATE provider_models SET updated_at=CASE WHEN NEW.updated_at=0 THEN ` + sqlNowMS + ` ELSE NEW.updated_at END
    WHERE provider_id=NEW.provider_id AND model=NEW.model;
  DELETE FROM sync_changes WHERE kind='model' AND key=(SELECT uuid||'|'||NEW.model FROM providers WHERE id=NEW.provider_id);
  INSERT INTO sync_changes(kind,key) SELECT 'model',uuid||'|'||NEW.model FROM providers WHERE id=NEW.provider_id;
END;
CREATE TRIGGER IF NOT EXISTS sync_models_upd AFTER UPDATE OF enabled ON provider_models
  WHEN NEW.updated_at=OLD.updated_at AND NEW.enabled IS NOT OLD.enabled BEGIN
  UPDATE provider_models SET updated_at=` + sqlNowMS + ` WHERE provider_id=NEW.provider_id AND model=NEW.model;
  DELETE FROM sync_changes WHERE kind='model' AND key=(SELECT uuid||'|'||NEW.model FROM providers WHERE id=NEW.provider_id);
  INSERT INTO sync_changes(kind,key) SELECT 'model',uuid||'|'||NEW.model FROM providers WHERE id=NEW.provider_id;
END;

CREATE TRIGGER IF NOT EXISTS sync_settings_ins AFTER INSERT ON settings WHEN NEW.key='app' BEGIN
  UPDATE sync_meta SET value=` + sqlNowMS + ` WHERE key='settings_at';
  DELETE FROM sync_changes WHERE kind='settings' AND key='app';
  INSERT INTO sync_changes(kind,key) VALUES('settings','app');
END;
CREATE TRIGGER IF NOT EXISTS sync_settings_upd AFTER UPDATE ON settings WHEN NEW.key='app' AND NEW.value IS NOT OLD.value BEGIN
  UPDATE sync_meta SET value=` + sqlNowMS + ` WHERE key='settings_at';
  DELETE FROM sync_changes WHERE kind='settings' AND key='app';
  INSERT INTO sync_changes(kind,key) VALUES('settings','app');
END;
`

// initSync adds the sync columns, backfills uuids on an existing database,
// installs the triggers and, once, records every existing row as changed so
// the first sync sends everything.
func (s *Store) initSync() error {
	cols := []struct{ table, col, def string }{
		{"chats", "uuid", "TEXT NOT NULL DEFAULT ''"},
		{"chats", "updated_at", "INTEGER NOT NULL DEFAULT 0"},
		{"chats", "origin", "TEXT NOT NULL DEFAULT ''"},
		{"messages", "uuid", "TEXT NOT NULL DEFAULT ''"},
		{"projects", "uuid", "TEXT NOT NULL DEFAULT ''"},
		{"projects", "updated_at", "INTEGER NOT NULL DEFAULT 0"},
		{"providers", "uuid", "TEXT NOT NULL DEFAULT ''"},
		{"providers", "updated_at", "INTEGER NOT NULL DEFAULT 0"},
		{"providers", "origin", "TEXT NOT NULL DEFAULT ''"},
		{"provider_models", "updated_at", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range cols {
		if _, err := s.addColumn(c.table, c.col, c.def); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`UPDATE chats SET uuid=` + sqlUUID + ` WHERE uuid=''`,
		`UPDATE chats SET updated_at=updated*1000 WHERE updated_at=0`,
		`UPDATE messages SET uuid=` + sqlUUID + ` WHERE uuid=''`,
		`UPDATE projects SET uuid=` + sqlUUID + ` WHERE uuid=''`,
		`UPDATE projects SET updated_at=created*1000 WHERE updated_at=0`,
		`UPDATE providers SET uuid=` + sqlUUID + ` WHERE uuid=''`,
		`UPDATE providers SET updated_at=created*1000 WHERE updated_at=0`,
		`UPDATE provider_models SET updated_at=CASE WHEN tested>0 THEN tested*1000 ELSE 1000 END WHERE updated_at=0`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	// Triggers are always re-created so an upgrade gets the current ones.
	var trig []string
	rows, err := s.db.Query(`SELECT name FROM sqlite_master WHERE type='trigger' AND name LIKE 'sync\_%' ESCAPE '\'`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			trig = append(trig, n)
		}
	}
	rows.Close()
	for _, n := range trig {
		if _, err := s.db.Exec(`DROP TRIGGER IF EXISTS "` + n + `"`); err != nil {
			return err
		}
	}
	if _, err := s.db.Exec(syncSchema); err != nil {
		return err
	}
	var seeded string
	_ = s.db.QueryRow(`SELECT value FROM settings WHERE key='sync_seeded'`).Scan(&seeded)
	if seeded != "" {
		return nil
	}
	for _, q := range []string{
		`INSERT OR IGNORE INTO sync_changes(kind,key) SELECT 'provider',uuid FROM providers ORDER BY id`,
		`INSERT OR IGNORE INTO sync_changes(kind,key) SELECT 'model',p.uuid||'|'||m.model FROM provider_models m JOIN providers p ON p.id=m.provider_id`,
		`INSERT OR IGNORE INTO sync_changes(kind,key) SELECT 'project',uuid FROM projects ORDER BY id`,
		`INSERT OR IGNORE INTO sync_changes(kind,key) SELECT 'chat',uuid FROM chats ORDER BY id`,
		`INSERT OR IGNORE INTO sync_changes(kind,key) SELECT 'msg',uuid FROM messages ORDER BY id`,
		`INSERT OR IGNORE INTO sync_changes(kind,key) SELECT 'settings','app' FROM settings WHERE key='app'`,
		`INSERT OR REPLACE INTO settings(key,value) VALUES('sync_seeded','1')`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// ---------- wire types ----------

// SyncItem is one changed entity: its current state, or a tombstone.
type SyncItem struct {
	Seq     int64           `json:"seq"`
	Kind    string          `json:"kind"`
	Key     string          `json:"key"` // uuid; "provider-uuid|model" for models; "app" for settings
	Deleted bool            `json:"deleted,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// SyncProviderData is a provider without its key unless keys are synced.
type SyncProviderData struct {
	UUID         string `json:"uuid"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	BaseURL      string `json:"base_url"`
	DefaultModel string `json:"default_model"`
	PricingURL   string `json:"pricing_url"`
	UpdatedAt    int64  `json:"updated_at"`
	HasKey       bool   `json:"has_key"`           // the sender has a key
	APIKey       string `json:"api_key,omitempty"` // only with "also sync API keys"
	KeyIncluded  bool   `json:"key_included,omitempty"`
}

// SyncModelData is one row of the model table (active or not).
type SyncModelData struct {
	ProviderUUID string `json:"provider_uuid"`
	Model        string `json:"model"`
	Enabled      bool   `json:"enabled"`
	UpdatedAt    int64  `json:"updated_at"`
}

// SyncProjectData is a project without its local folder / SSH server.
type SyncProjectData struct {
	UUID         string `json:"uuid"`
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
	GitHubRepo   string `json:"github_repo"`
	GitHubBranch string `json:"github_branch"`
	GitHubMode   string `json:"github_mode"`
	UpdatedAt    int64  `json:"updated_at"`
}

// SyncChatData is a chat's metadata (LWW by UpdatedAt) and totals (max).
type SyncChatData struct {
	UUID         string  `json:"uuid"`
	Title        string  `json:"title"`
	ProjectUUID  string  `json:"project_uuid,omitempty"`
	ProviderUUID string  `json:"provider_uuid,omitempty"`
	Model        string  `json:"model"`
	CostCap      float64 `json:"cost_cap"`
	Cost         float64 `json:"cost"`
	TokensIn     int64   `json:"tokens_in"`
	TokensOut    int64   `json:"tokens_out"`
	Created      int64   `json:"created"`
	UpdatedAt    int64   `json:"updated_at"`
	Ctx          string  `json:"ctx,omitempty"`      // ChatContext JSON (per-chat context settings)
	KeyNotes     string  `json:"keynotes,omitempty"` // lean-mode key notes
}

// SyncMsgData is one message (append-only).
type SyncMsgData struct {
	UUID         string          `json:"uuid"`
	ChatUUID     string          `json:"chat_uuid"`
	Role         string          `json:"role"`
	Msg          json.RawMessage `json:"msg"`
	Model        string          `json:"model,omitempty"`
	InputTokens  int             `json:"input_tokens,omitempty"`
	OutputTokens int             `json:"output_tokens,omitempty"`
	Cost         float64         `json:"cost,omitempty"`
	Created      int64           `json:"created"`
}

// SyncSettingsData is the part of Settings that makes sense on both sides.
// Not synced: approval modes, allowed folders, browser and exit-proxy
// settings, shell timeout (host specific or secret).
type SyncSettingsData struct {
	UpdatedAt           int64            `json:"updated_at"`
	AgentStyle          string           `json:"agent_style"`
	SummarizeLevel      string           `json:"summarize_level"`
	DefaultCostCap      float64          `json:"default_cost_cap"`
	MaxSteps            int              `json:"max_steps"`
	MaxOutputTokens     int              `json:"max_output_tokens"`
	DefaultProviderUUID string           `json:"default_provider_uuid,omitempty"`
	DefaultModel        string           `json:"default_model"`
	CustomInstructions  string           `json:"custom_instructions"`
	ContextBudget       int              `json:"context_budget"`
	Fallback            []SyncModelRef   `json:"fallback_models"`
	SwitchAfterSec      int              `json:"silence_switch_sec"`
	MemoryEnabled       bool             `json:"memory_enabled"`
	MemoryAuto          string           `json:"memory_auto"`
	Pricing             map[string]Price `json:"pricing"`
	UsdTomanRate        float64          `json:"usd_toman_rate"`
	Context             *ContextPrefs    `json:"context,omitempty"`
	HideMsgCost         bool             `json:"hide_msg_cost,omitempty"`
}

// SyncModelRef is a ModelRef with the provider's uuid.
type SyncModelRef struct {
	ProviderUUID string `json:"provider_uuid"`
	Model        string `json:"model"`
}

// SyncOptions decide what leaves / enters this side.
type SyncOptions struct {
	// Origin: on export, changes with this origin are skipped (they came
	// from the peer); on apply, the changes made are tagged with it.
	Origin   string
	WithKeys bool
	Decrypt  func(string) (string, error)
	Encrypt  func(string) (string, error)
	// ProviderOut / ProviderIn translate provider uuids between the sides
	// ("" or the same uuid = unchanged). Desktop: its LM Studio provider is
	// the server's pc_node provider of this PC.
	ProviderOut func(local string) string
	ProviderIn  func(remote string) string
	// SkipOut drops a local provider from export (desktop: LM Studio, and
	// the online copies of the server's providers).
	SkipOut func(p SyncProviderData) bool
	// AcceptIn may change an incoming provider or refuse it (false). local
	// is the existing row with that uuid, if any.
	AcceptIn func(p *SyncProviderData, local *Provider) bool
}

func mapUUID(f func(string) string, u string) string {
	if f == nil || u == "" {
		return u
	}
	if m := f(u); m != "" {
		return m
	}
	return u
}

// ---------- cursors and counts ----------

// SyncMaxSeq is the newest change number.
func (s *Store) SyncMaxSeq() int64 {
	var n sql.NullInt64
	_ = s.db.QueryRow(`SELECT MAX(seq) FROM sync_changes`).Scan(&n)
	return n.Int64
}

// SyncPending counts changes of a kind after a cursor not made by origin.
func (s *Store) SyncPending(kind string, after int64, skipOrigin string) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sync_changes WHERE kind=? AND seq>? AND origin<>?`, kind, after, skipOrigin).Scan(&n)
	return n
}

// ---------- export ----------

const maxBatchBytes = 4 << 20

// SyncExport returns up to limit changed entities of kind after the cursor
// (skipping ones whose origin is opt.Origin), the cursor to continue from,
// and how many changes remain after it.
func (s *Store) SyncExport(kind string, after int64, limit int, opt SyncOptions) (items []SyncItem, next int64, remaining int, err error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT seq,key,origin FROM sync_changes WHERE kind=? AND seq>? ORDER BY seq LIMIT ?`, kind, after, limit)
	if err != nil {
		return nil, after, 0, err
	}
	type ch struct {
		seq         int64
		key, origin string
	}
	var chs []ch
	for rows.Next() {
		var c ch
		if err := rows.Scan(&c.seq, &c.key, &c.origin); err != nil {
			rows.Close()
			return nil, after, 0, err
		}
		chs = append(chs, c)
	}
	rows.Close()
	next = after
	size := 0
	items = []SyncItem{}
	for _, c := range chs {
		if size > maxBatchBytes {
			break
		}
		next = c.seq
		if opt.Origin != "" && c.origin == opt.Origin {
			continue
		}
		it, ok, err := s.exportOne(kind, c.key, opt)
		if err != nil {
			return nil, after, 0, err
		}
		if !ok {
			continue
		}
		it.Seq = c.seq
		size += len(it.Data) + len(it.Key) + 64
		items = append(items, it)
	}
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sync_changes WHERE kind=? AND seq>?`, kind, next).Scan(&remaining)
	return items, next, remaining, nil
}

func (s *Store) tombstoned(q queryer, kind, uuid string) bool {
	var n int
	_ = q.QueryRow(`SELECT COUNT(*) FROM sync_tombstones WHERE kind=? AND uuid=?`, kind, uuid).Scan(&n)
	return n > 0
}

func (s *Store) exportOne(kind, key string, opt SyncOptions) (SyncItem, bool, error) {
	it := SyncItem{Kind: kind, Key: key}
	gone := func() (SyncItem, bool, error) {
		if s.tombstoned(s.db, kind, key) {
			it.Deleted = true
			return it, true, nil
		}
		return it, false, nil // changed and gone without a tombstone (cascade): nothing to send
	}
	var data any
	switch kind {
	case SyncProvider:
		var p Provider
		var d SyncProviderData
		err := s.db.QueryRow(`SELECT id,name,kind,base_url,api_key_enc,default_model,pricing_url,uuid,updated_at FROM providers WHERE uuid=?`, key).
			Scan(&p.ID, &d.Name, &d.Kind, &d.BaseURL, &p.APIKeyEnc, &d.DefaultModel, &d.PricingURL, &d.UUID, &d.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return gone()
		}
		if err != nil {
			return it, false, err
		}
		d.HasKey = p.APIKeyEnc != ""
		if opt.SkipOut != nil && opt.SkipOut(d) {
			return it, false, nil
		}
		if opt.WithKeys && d.HasKey && opt.Decrypt != nil {
			k, err := opt.Decrypt(p.APIKeyEnc)
			if err == nil {
				d.APIKey, d.KeyIncluded = k, true
			}
		}
		d.UUID = mapUUID(opt.ProviderOut, d.UUID)
		it.Key = d.UUID
		data = d
	case SyncModel:
		pu, model, ok := strings.Cut(key, "|")
		if !ok {
			return it, false, nil
		}
		var d SyncModelData
		var en int
		var pkind, pbase, penc string
		err := s.db.QueryRow(`SELECT m.enabled,m.updated_at,p.kind,p.base_url,p.api_key_enc FROM provider_models m JOIN providers p ON p.id=m.provider_id WHERE p.uuid=? AND m.model=?`, pu, model).
			Scan(&en, &d.UpdatedAt, &pkind, &pbase, &penc)
		if errors.Is(err, sql.ErrNoRows) {
			return it, false, nil
		}
		if err != nil {
			return it, false, err
		}
		if opt.SkipOut != nil && opt.SkipOut(SyncProviderData{UUID: pu, Kind: pkind, BaseURL: pbase, HasKey: penc != ""}) && mapUUID(opt.ProviderOut, pu) == pu {
			return it, false, nil
		}
		d.ProviderUUID, d.Model, d.Enabled = mapUUID(opt.ProviderOut, pu), model, en != 0
		it.Key = d.ProviderUUID + "|" + model
		data = d
	case SyncProject:
		var d SyncProjectData
		err := s.db.QueryRow(`SELECT uuid,name,instructions,github_repo,github_branch,github_mode,updated_at FROM projects WHERE uuid=?`, key).
			Scan(&d.UUID, &d.Name, &d.Instructions, &d.GitHubRepo, &d.GitHubBranch, &d.GitHubMode, &d.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return gone()
		}
		if err != nil {
			return it, false, err
		}
		data = d
	case SyncChat:
		var d SyncChatData
		err := s.db.QueryRow(`SELECT c.uuid,c.title,COALESCE(pj.uuid,''),COALESCE(pv.uuid,''),c.model,c.cost_cap,c.cost,c.tokens_in,c.tokens_out,c.created,c.updated_at,c.ctx,c.keynotes
			FROM chats c LEFT JOIN projects pj ON pj.id=c.project_id LEFT JOIN providers pv ON pv.id=c.provider_id WHERE c.uuid=?`, key).
			Scan(&d.UUID, &d.Title, &d.ProjectUUID, &d.ProviderUUID, &d.Model, &d.CostCap, &d.Cost, &d.TokensIn, &d.TokensOut, &d.Created, &d.UpdatedAt, &d.Ctx, &d.KeyNotes)
		if errors.Is(err, sql.ErrNoRows) {
			return gone()
		}
		if err != nil {
			return it, false, err
		}
		d.ProviderUUID = mapUUID(opt.ProviderOut, d.ProviderUUID)
		data = d
	case SyncMsg:
		var d SyncMsgData
		var raw string
		err := s.db.QueryRow(`SELECT m.uuid,c.uuid,m.role,m.data,m.model,m.input_tokens,m.output_tokens,m.cost,m.created
			FROM messages m JOIN chats c ON c.id=m.chat_id WHERE m.uuid=?`, key).
			Scan(&d.UUID, &d.ChatUUID, &d.Role, &raw, &d.Model, &d.InputTokens, &d.OutputTokens, &d.Cost, &d.Created)
		if errors.Is(err, sql.ErrNoRows) {
			return gone()
		}
		if err != nil {
			return it, false, err
		}
		d.Msg = json.RawMessage(raw)
		data = d
	case SyncSettings:
		st, err := s.GetSettings()
		if err != nil {
			return it, false, err
		}
		d := SyncSettingsData{AgentStyle: st.AgentStyle, SummarizeLevel: st.SummarizeLevel, DefaultCostCap: st.DefaultCostCap,
			MaxSteps: st.MaxSteps, MaxOutputTokens: st.MaxOutputTokens, DefaultModel: st.DefaultModel, CustomInstructions: st.CustomInstructions,
			ContextBudget: st.ContextBudget, SwitchAfterSec: st.SwitchAfterSec, MemoryEnabled: st.MemoryEnabled, MemoryAuto: st.MemoryAuto,
			Pricing: st.Pricing, UsdTomanRate: st.UsdTomanRate, Fallback: []SyncModelRef{}, HideMsgCost: st.HideMsgCost}
		ctxp := st.Context
		d.Context = &ctxp
		d.UpdatedAt = s.settingsSyncAt(s.db)
		d.DefaultProviderUUID = mapUUID(opt.ProviderOut, s.providerUUID(s.db, st.DefaultProviderID))
		for _, f := range st.FallbackModels {
			if u := s.providerUUID(s.db, f.ProviderID); u != "" {
				d.Fallback = append(d.Fallback, SyncModelRef{ProviderUUID: mapUUID(opt.ProviderOut, u), Model: f.Model})
			}
		}
		data = d
	default:
		return it, false, fmt.Errorf("unknown sync kind %q", kind)
	}
	b, err := json.Marshal(data)
	if err != nil {
		return it, false, err
	}
	it.Data = b
	return it, true, nil
}

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

func (s *Store) providerUUID(q queryer, id int64) string {
	if id == 0 {
		return ""
	}
	var u string
	_ = q.QueryRow(`SELECT uuid FROM providers WHERE id=?`, id).Scan(&u)
	return u
}

func (s *Store) settingsSyncAt(q queryer) int64 {
	var v int64
	_ = q.QueryRow(`SELECT value FROM sync_meta WHERE key='settings_at'`).Scan(&v)
	return v
}

func idByUUID(q queryer, table, uuid string) int64 {
	if uuid == "" {
		return 0
	}
	var id int64
	_ = q.QueryRow(`SELECT id FROM `+table+` WHERE uuid=?`, uuid).Scan(&id)
	return id
}

// ---------- apply ----------

// SyncApply applies items from the other side in one transaction and tags
// the changes it makes with opt.Origin. It is idempotent: applying the same
// items again changes nothing. It returns how many items changed something.
func (s *Store) SyncApply(ctx context.Context, items []SyncItem, opt SyncOptions) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	var before int64
	var mx sql.NullInt64
	if err := tx.QueryRow(`SELECT MAX(seq) FROM sync_changes`).Scan(&mx); err != nil {
		return 0, err
	}
	before = mx.Int64
	n := 0
	for _, it := range items {
		changed, err := s.applyOne(tx, it, opt)
		if err != nil {
			return n, fmt.Errorf("%s %s: %w", it.Kind, it.Key, err)
		}
		if changed {
			n++
		}
	}
	if _, err := tx.Exec(`UPDATE sync_changes SET origin=? WHERE seq>?`, opt.Origin, before); err != nil {
		return n, err
	}
	return n, tx.Commit()
}

// ErrSyncOrder means an item refers to something not here yet (retry later).
var ErrSyncOrder = errors.New("refers to an item that has not arrived yet")

func (s *Store) applyOne(tx *sql.Tx, it SyncItem, opt SyncOptions) (bool, error) {
	if it.Deleted {
		switch it.Kind {
		case SyncChat:
			id := idByUUID(tx, "chats", it.Key)
			if id == 0 {
				_, err := tx.Exec(`INSERT OR IGNORE INTO sync_tombstones(kind,uuid,at) VALUES('chat',?,`+sqlNowMS+`)`, it.Key)
				return false, err
			}
			for _, q := range []string{`DELETE FROM messages WHERE chat_id=?`, `DELETE FROM traces WHERE chat_id=?`, `DELETE FROM file_snapshots WHERE chat_id=?`, `DELETE FROM chats WHERE id=?`} {
				if _, err := tx.Exec(q, id); err != nil {
					return false, err
				}
			}
			return true, nil
		case SyncMsg:
			r, err := tx.Exec(`DELETE FROM messages WHERE uuid=?`, it.Key)
			if err != nil {
				return false, err
			}
			n, _ := r.RowsAffected()
			return n > 0, nil
		case SyncProject:
			id := idByUUID(tx, "projects", it.Key)
			if id == 0 {
				return false, nil
			}
			if _, err := tx.Exec(`UPDATE chats SET project_id=0 WHERE project_id=?`, id); err != nil {
				return false, err
			}
			_, err := tx.Exec(`DELETE FROM projects WHERE id=?`, id)
			return err == nil, err
		case SyncProvider:
			u := mapUUID(opt.ProviderIn, it.Key)
			if u != it.Key { // a mapped provider (LM Studio) is the desktop's own
				return false, nil
			}
			r, err := tx.Exec(`DELETE FROM providers WHERE uuid=? AND origin<>''`, u)
			if err != nil {
				return false, err
			}
			n, _ := r.RowsAffected()
			return n > 0, nil
		}
		return false, nil
	}
	switch it.Kind {
	case SyncProvider:
		var d SyncProviderData
		if err := json.Unmarshal(it.Data, &d); err != nil {
			return false, err
		}
		if s.tombstoned(tx, SyncProvider, d.UUID) {
			return false, nil
		}
		var local *Provider
		var lp Provider
		var lat int64
		err := tx.QueryRow(`SELECT id,name,kind,base_url,api_key_enc,default_model,pricing_url,updated_at FROM providers WHERE uuid=?`, d.UUID).
			Scan(&lp.ID, &lp.Name, &lp.Kind, &lp.BaseURL, &lp.APIKeyEnc, &lp.DefaultModel, &lp.PricingURL, &lat)
		if err == nil {
			lp.HasKey = lp.APIKeyEnc != ""
			local = &lp
		} else if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if opt.AcceptIn != nil && !opt.AcceptIn(&d, local) {
			return false, nil
		}
		keyEnc := ""
		if local != nil {
			keyEnc = local.APIKeyEnc
		}
		if d.KeyIncluded && opt.Encrypt != nil {
			enc, err := opt.Encrypt(d.APIKey)
			if err != nil {
				return false, err
			}
			keyEnc = enc
		}
		if local == nil {
			_, err := tx.Exec(`INSERT INTO providers(name,kind,base_url,api_key_enc,default_model,pricing_url,created,uuid,updated_at,origin) VALUES(?,?,?,?,?,?,?,?,?,'remote')`,
				d.Name, d.Kind, d.BaseURL, keyEnc, d.DefaultModel, d.PricingURL, d.UpdatedAt/1000, d.UUID, d.UpdatedAt)
			return err == nil, err
		}
		if d.UpdatedAt <= lat && !(d.KeyIncluded && keyEnc != local.APIKeyEnc) && d.Kind == local.Kind {
			return false, nil
		}
		at := max(d.UpdatedAt, lat)
		_, err = tx.Exec(`UPDATE providers SET name=?,kind=?,base_url=?,api_key_enc=?,default_model=?,pricing_url=?,updated_at=? WHERE id=?`,
			d.Name, d.Kind, d.BaseURL, keyEnc, d.DefaultModel, d.PricingURL, at, local.ID)
		return err == nil, err
	case SyncModel:
		var d SyncModelData
		if err := json.Unmarshal(it.Data, &d); err != nil {
			return false, err
		}
		pid := idByUUID(tx, "providers", mapUUID(opt.ProviderIn, d.ProviderUUID))
		if pid == 0 {
			return false, nil // provider not synced here (refused or skipped)
		}
		var lat int64
		var en int
		err := tx.QueryRow(`SELECT updated_at,enabled FROM provider_models WHERE provider_id=? AND model=?`, pid, d.Model).Scan(&lat, &en)
		if err == nil && (d.UpdatedAt <= lat || (en != 0) == d.Enabled) {
			if (en != 0) == d.Enabled && d.UpdatedAt > lat {
				_, err := tx.Exec(`UPDATE provider_models SET updated_at=? WHERE provider_id=? AND model=?`, d.UpdatedAt, pid, d.Model)
				return false, err
			}
			return false, nil
		}
		_, err = tx.Exec(`INSERT INTO provider_models(provider_id,model,enabled,updated_at) VALUES(?,?,?,?)
			ON CONFLICT(provider_id,model) DO UPDATE SET enabled=excluded.enabled,updated_at=excluded.updated_at`, pid, d.Model, boolInt(d.Enabled), d.UpdatedAt)
		return err == nil, err
	case SyncProject:
		var d SyncProjectData
		if err := json.Unmarshal(it.Data, &d); err != nil {
			return false, err
		}
		if s.tombstoned(tx, SyncProject, d.UUID) {
			return false, nil
		}
		var id, lat int64
		err := tx.QueryRow(`SELECT id,updated_at FROM projects WHERE uuid=?`, d.UUID).Scan(&id, &lat)
		if errors.Is(err, sql.ErrNoRows) {
			_, err := tx.Exec(`INSERT INTO projects(name,instructions,github_repo,github_branch,github_mode,created,uuid,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
				d.Name, d.Instructions, d.GitHubRepo, d.GitHubBranch, nonEmptyMode(d.GitHubMode), d.UpdatedAt/1000, d.UUID, d.UpdatedAt)
			return err == nil, err
		}
		if err != nil || d.UpdatedAt <= lat {
			return false, err
		}
		_, err = tx.Exec(`UPDATE projects SET name=?,instructions=?,github_repo=?,github_branch=?,github_mode=?,updated_at=? WHERE id=?`,
			d.Name, d.Instructions, d.GitHubRepo, d.GitHubBranch, nonEmptyMode(d.GitHubMode), d.UpdatedAt, id)
		return err == nil, err
	case SyncChat:
		var d SyncChatData
		if err := json.Unmarshal(it.Data, &d); err != nil {
			return false, err
		}
		if s.tombstoned(tx, SyncChat, d.UUID) {
			return false, nil
		}
		proj := idByUUID(tx, "projects", d.ProjectUUID)
		prov := idByUUID(tx, "providers", mapUUID(opt.ProviderIn, d.ProviderUUID))
		var c Chat
		var lat int64
		err := tx.QueryRow(`SELECT id,project_id,provider_id,cost,tokens_in,tokens_out,updated_at FROM chats WHERE uuid=?`, d.UUID).
			Scan(&c.ID, &c.ProjectID, &c.ProviderID, &c.Cost, &c.TokensIn, &c.TokensOut, &lat)
		if errors.Is(err, sql.ErrNoRows) {
			_, err := tx.Exec(`INSERT INTO chats(project_id,title,provider_id,model,state,cost,cost_cap,tokens_in,tokens_out,created,updated,uuid,updated_at,origin,ctx,keynotes)
				VALUES(?,?,?,?,'idle',?,?,?,?,?,?,?,?,'remote',?,?)`,
				proj, d.Title, prov, d.Model, d.Cost, d.CostCap, d.TokensIn, d.TokensOut, d.Created, d.Created, d.UUID, d.UpdatedAt, d.Ctx, d.KeyNotes)
			return err == nil, err
		}
		if err != nil {
			return false, err
		}
		changed := false
		if d.UpdatedAt > lat {
			if prov == 0 && d.ProviderUUID != "" {
				prov = c.ProviderID // provider not known here: keep the local choice
			}
			if proj == 0 && d.ProjectUUID != "" {
				proj = c.ProjectID
			}
			if _, err := tx.Exec(`UPDATE chats SET title=?,project_id=?,provider_id=?,model=?,cost_cap=?,ctx=?,keynotes=?,updated_at=? WHERE id=?`,
				d.Title, proj, prov, d.Model, d.CostCap, d.Ctx, d.KeyNotes, d.UpdatedAt, c.ID); err != nil {
				return false, err
			}
			changed = true
		}
		if d.Cost > c.Cost || d.TokensIn > c.TokensIn || d.TokensOut > c.TokensOut {
			if _, err := tx.Exec(`UPDATE chats SET cost=MAX(cost,?),tokens_in=MAX(tokens_in,?),tokens_out=MAX(tokens_out,?) WHERE id=?`,
				d.Cost, d.TokensIn, d.TokensOut, c.ID); err != nil {
				return false, err
			}
			changed = true
		}
		return changed, nil
	case SyncMsg:
		var d SyncMsgData
		if err := json.Unmarshal(it.Data, &d); err != nil {
			return false, err
		}
		if idByUUID(tx, "messages", d.UUID) != 0 || s.tombstoned(tx, SyncMsg, d.UUID) {
			return false, nil
		}
		chat := idByUUID(tx, "chats", d.ChatUUID)
		if chat == 0 {
			if s.tombstoned(tx, SyncChat, d.ChatUUID) {
				return false, nil
			}
			return false, ErrSyncOrder
		}
		if !json.Valid(d.Msg) {
			return false, errors.New("bad message data")
		}
		if _, err := tx.Exec(`INSERT INTO messages(chat_id,role,data,model,input_tokens,output_tokens,cost,created,uuid) VALUES(?,?,?,?,?,?,?,?,?)`,
			chat, d.Role, string(d.Msg), d.Model, d.InputTokens, d.OutputTokens, d.Cost, d.Created, d.UUID); err != nil {
			return false, err
		}
		_, err := tx.Exec(`UPDATE chats SET updated=MAX(updated,?) WHERE id=?`, d.Created, chat)
		return true, err
	case SyncSettings:
		var d SyncSettingsData
		if err := json.Unmarshal(it.Data, &d); err != nil {
			return false, err
		}
		if d.UpdatedAt <= s.settingsSyncAt(tx) {
			return false, nil
		}
		st := DefaultSettings()
		var v string
		if err := tx.QueryRow(`SELECT value FROM settings WHERE key='app'`).Scan(&v); err == nil {
			_ = json.Unmarshal([]byte(v), &st)
		}
		st.AgentStyle, st.SummarizeLevel, st.DefaultCostCap = d.AgentStyle, d.SummarizeLevel, d.DefaultCostCap
		st.MaxSteps, st.MaxOutputTokens, st.DefaultModel = d.MaxSteps, d.MaxOutputTokens, d.DefaultModel
		st.CustomInstructions, st.ContextBudget, st.SwitchAfterSec = d.CustomInstructions, d.ContextBudget, d.SwitchAfterSec
		st.MemoryEnabled, st.MemoryAuto, st.UsdTomanRate = d.MemoryEnabled, d.MemoryAuto, d.UsdTomanRate
		st.HideMsgCost = d.HideMsgCost
		if d.Context != nil {
			st.Context = *d.Context
		}
		if d.Pricing != nil {
			st.Pricing = d.Pricing
		}
		if id := idByUUID(tx, "providers", mapUUID(opt.ProviderIn, d.DefaultProviderUUID)); id != 0 || d.DefaultProviderUUID == "" {
			st.DefaultProviderID = id
		}
		fb := []ModelRef{}
		for _, f := range d.Fallback {
			if id := idByUUID(tx, "providers", mapUUID(opt.ProviderIn, f.ProviderUUID)); id != 0 {
				fb = append(fb, ModelRef{ProviderID: id, Model: f.Model})
			}
		}
		st.FallbackModels = fb
		b, err := json.Marshal(st)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES('app',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(b)); err != nil {
			return false, err
		}
		_, err = tx.Exec(`UPDATE sync_meta SET value=? WHERE key='settings_at'`, d.UpdatedAt)
		return err == nil, err
	}
	return false, fmt.Errorf("unknown sync kind %q", it.Kind)
}

func nonEmptyMode(m string) string {
	if m == "" {
		return "pr"
	}
	return m
}

// ---------- helpers for the app ----------

// ChatUUID returns a chat's uuid ("" when missing).
func (s *Store) ChatUUID(id int64) string {
	var u string
	_ = s.db.QueryRow(`SELECT uuid FROM chats WHERE id=?`, id).Scan(&u)
	return u
}

// ChatIDByUUID finds a chat by uuid (0 when missing).
func (s *Store) ChatIDByUUID(uuid string) int64 { return idByUUID(s.db, "chats", uuid) }

// ProviderByUUID loads a provider by uuid.
func (s *Store) ProviderByUUID(uuid string) (Provider, error) {
	id := idByUUID(s.db, "providers", uuid)
	if id == 0 {
		return Provider{}, ErrNotFound
	}
	return s.GetProvider(id)
}

// ProviderUUID returns a provider's uuid.
func (s *Store) ProviderUUID(id int64) string { return s.providerUUID(s.db, id) }

// SyncMarkAll records every row of a kind as changed (resends them).
func (s *Store) SyncMarkAll(kind string) (int64, error) {
	var q string
	switch kind {
	case SyncProvider:
		if _, err := s.db.Exec(`DELETE FROM sync_changes WHERE kind='provider'`); err != nil {
			return 0, err
		}
		q = `INSERT INTO sync_changes(kind,key) SELECT 'provider',uuid FROM providers ORDER BY id`
	default:
		return 0, fmt.Errorf("cannot re-mark %q", kind)
	}
	r, err := s.db.Exec(q)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// SetSettingsSyncAt sets the time the synced settings count as changed
// (0 on a new pairing: the online panel's settings win the first sync).
func (s *Store) SetSettingsSyncAt(ms int64) error {
	_, err := s.db.Exec(`UPDATE sync_meta SET value=? WHERE key='settings_at'`, ms)
	return err
}
