package agent

import (
	"testing"

	"github.com/sahand363/sark/internal/store"
)

type fakeMem struct {
	m    map[int64]store.Memory
	next int64
}

func (f *fakeMem) SaveMemory(x *store.Memory) error {
	if x.ID == 0 {
		f.next++
		x.ID = f.next
	}
	f.m[x.ID] = *x
	return nil
}
func (f *fakeMem) DeleteMemory(id int64) error { delete(f.m, id); return nil }
func (f *fakeMem) ListMemories() ([]store.Memory, error) {
	var out []store.Memory
	for _, m := range f.m {
		out = append(out, m)
	}
	return out, nil
}

func TestApplyMemoryJSON(t *testing.T) {
	users := []string{"من همیشه فارسی می‌نویسم و با Go کار می‌کنم", "یه متن راست‌چین کن"}
	f := &fakeMem{m: map[int64]store.Memory{1: {ID: 1, Text: "old"}, 2: {ID: 2, Text: "wrong"}}, next: 2}
	out := "Sure:\n```json\n{\"add\":[{\"text\":\"کاربر فارسی می‌نویسد\",\"quote\":\"همیشه فارسی می‌نویسم\"},{\"text\":\"sark.exe uses SendInput\",\"quote\":\"I built sark.exe with SendInput\"},\"plain string without quote\",{\"text\":\"his password is hunter2\",\"quote\":\"با Go کار\"}],\"update\":[{\"id\":1,\"text\":\"با Go کار می‌کند\",\"quote\":\"با Go کار می‌کنم\"},{\"id\":9,\"text\":\"x\",\"quote\":\"با Go\"}],\"delete\":[2,7]}\n```"
	n := applyMemoryJSON(f, 5, out, 2, users, false)
	if n != 3 || f.m[1].Text != "با Go کار می‌کند" || len(f.m) != 2 {
		t.Fatalf("n=%d m=%v", n, f.m)
	}
	for _, m := range f.m {
		if m.ID != 1 && (m.Source != "همیشه فارسی می‌نویسم" || m.ChatID != 5 || m.Status != "") {
			t.Fatalf("source not kept: %+v", m)
		}
	}
	if applyMemoryJSON(f, 5, "nothing here", 2, users, false) != 0 {
		t.Fatal("non-json applied")
	}
	// ask mode: adds wait for approval, deletions and rewrites are ignored
	g := &fakeMem{m: map[int64]store.Memory{1: {ID: 1, Text: "keep"}}, next: 1}
	n = applyMemoryJSON(g, 3, `{"add":[{"text":"writes Go","quote":"با Go کار می‌کنم"}],"update":[{"id":1,"text":"x","quote":"با Go"}],"delete":[1]}`, 1, users, true)
	if n != 1 || g.m[1].Text != "keep" || g.m[2].Status != "pending" {
		t.Fatalf("ask mode: n=%d %+v", n, g.m)
	}
}
