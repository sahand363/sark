package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/sahand363/sark/internal/llm"
)

// An existing (pre-0.4.0) database upgrades: uuids are backfilled, every
// row is recorded for the first sync, and opening again changes nothing.
func TestSyncMigrationOfOldDB(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO providers(name,kind,base_url,api_key_enc,created) VALUES('P','openai','','',1)`,
		`INSERT INTO provider_models(provider_id,model,enabled) VALUES(1,'gpt-5',1)`,
		`INSERT INTO projects(name,created) VALUES('Proj',1)`,
		`INSERT INTO chats(title,project_id,provider_id,model,created,updated) VALUES('a',1,1,'gpt-5',1,2)`,
		`INSERT INTO chats(title,created,updated) VALUES('b',1,3)`,
		`INSERT INTO messages(chat_id,role,data,created) VALUES(1,'user','{"role":"user","content":"hi"}',1)`,
		`INSERT INTO messages(chat_id,role,data,created) VALUES(1,'assistant','{"role":"assistant","content":"yo"}',2)`,
		`INSERT INTO settings(key,value) VALUES('app','{"max_steps":42}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	uuids := map[string]bool{}
	for _, tb := range []string{"chats", "messages", "projects", "providers"} {
		rows, err := st.db.Query(`SELECT uuid FROM ` + tb)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var u string
			_ = rows.Scan(&u)
			if len(u) != 36 || uuids[u] {
				t.Fatalf("%s: bad or duplicate uuid %q", tb, u)
			}
			uuids[u] = true
		}
		rows.Close()
	}
	if len(uuids) != 6 {
		t.Fatalf("want 6 uuids, got %d", len(uuids))
	}
	counts := map[string]int{}
	for _, k := range SyncKinds {
		items, _, _, err := st.SyncExport(k, 0, 100, SyncOptions{})
		if err != nil {
			t.Fatal(k, err)
		}
		counts[k] = len(items)
	}
	want := map[string]int{SyncProvider: 1, SyncModel: 1, SyncProject: 1, SyncChat: 2, SyncMsg: 2, SyncSettings: 1}
	for k, n := range want {
		if counts[k] != n {
			t.Fatalf("first sync of %s: %d items, want %d (%v)", k, counts[k], n, counts)
		}
	}
	u1 := st.ChatUUID(1)
	seq := st.SyncMaxSeq()
	st.Close()
	st, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.ChatUUID(1) != u1 || st.SyncMaxSeq() != seq {
		t.Fatal("reopening changed uuids or recorded changes")
	}
	// Normal writes keep working and are recorded.
	c := Chat{Title: "new", CostCap: 2}
	if err := st.CreateChat(&c); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMessage(&StoredMessage{ChatID: c.ID, Msg: llm.Message{Role: "user", Content: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetModelEnabled(1, "gpt-5", false); err != nil {
		t.Fatal(err)
	}
	if err := st.SetModelEnabled(1, "gpt-5", true); err != nil { // upsert path twice
		t.Fatal(err)
	}
	set, _ := st.GetSettings()
	set.MaxSteps = 7
	for i := 0; i < 2; i++ {
		if err := st.SaveSettings(set); err != nil {
			t.Fatal(err)
		}
		set.MaxSteps++
	}
	if n := st.SyncPending(SyncMsg, seq, "none"); n != 1 {
		t.Fatalf("pending messages %d", n)
	}
	if st.ChatUUID(c.ID) == "" {
		t.Fatal("new chat has no uuid")
	}
	// Applying the same batch twice is a no-op the second time.
	items, _, _, _ := st.SyncExport(SyncMsg, 0, 100, SyncOptions{})
	n, err := st.SyncApply(context.Background(), items, SyncOptions{Origin: "x"})
	if err != nil || n != 0 {
		t.Fatalf("re-apply own items: %d %v", n, err)
	}
}
