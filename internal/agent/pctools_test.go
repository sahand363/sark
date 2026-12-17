package agent

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/store"
)

// A node paired over the real relay: the pc_* tools appear only while it is
// online, read its shared folder, and pc_run asks first in "ask" mode.
func TestPCTools(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := New(st, nil)
	e := &runEnv{settings: store.Settings{ApprovalMode: "safe"}}
	if defs := PCToolDefs(a.onlineNodes()); defs != nil {
		t.Fatal("pc tools offered without a node")
	}
	relay := httptest.NewServer(a.Devices.Handler())
	defer relay.Close()
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "todo.txt"), []byte("buy milk\n"), 0o644)
	code, _ := a.Devices.Pair.NewCode()
	cfg := node.Config{Enabled: true, ServerURL: relay.URL, Name: "Desk", Folders: []node.Folder{{Path: dir, Write: true}}, Run: node.RunAsk}
	c := node.NewClient(cfg, "")
	c.Pair(cfg, code)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go c.Run(ctx)
	for c.Status().State != "online" && ctx.Err() == nil {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)

	defs := PCToolDefs(a.onlineNodes())
	names := map[string]bool{}
	for _, d := range defs {
		names[d.Name] = true
		if !json.Valid(d.Schema) {
			t.Fatalf("%s: bad schema", d.Name)
		}
	}
	if !names["pc_read"] || !names["pc_run"] {
		t.Fatalf("tools %v", names)
	}
	if p := pcPrompt(a.onlineNodes()); !strings.Contains(p, "Desk") || !strings.Contains(p, "read-write") {
		t.Fatalf("prompt %q", p)
	}
	out, err := a.pcTool(ctx, "pc_read", map[string]any{"path": filepath.Join(dir, "todo.txt")}, false)
	if err != nil || out != "buy milk\n" {
		t.Fatalf("pc_read %q %v", out, err)
	}
	if _, err := a.pcTool(ctx, "pc_read", map[string]any{"path": "/etc/passwd"}, false); err == nil {
		t.Fatal("read outside the shared folder worked")
	}
	if !a.pcNeedsApproval(e, "pc_run", map[string]any{"command": "echo hi"}) {
		t.Fatal("pc_run in ask mode must ask")
	}
	if a.pcNeedsApproval(e, "pc_read", nil) || a.pcNeedsApproval(e, "pc_write", nil) {
		t.Fatal("reads/writes asked in safe mode")
	}
	if _, err := a.pcTool(ctx, "pc_run", map[string]any{"command": "echo hi"}, false); err == nil {
		t.Fatal("unapproved run worked")
	}
	out, err = a.pcTool(ctx, "pc_run", map[string]any{"command": "echo hi"}, true)
	if err != nil || !strings.Contains(out, "hi") {
		t.Fatalf("approved run %q %v", out, err)
	}

	// The PC model provider resolves through the agent's transport.
	if _, err := llm.ListModels(ctx, llm.ProviderConfig{Kind: llm.KindPCNode, BaseURL: "device:999"}); err == nil {
		t.Fatal("unknown device worked")
	}
	cancel()
	for i := 0; i < 100 && len(a.onlineNodes()) > 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if PCToolDefs(a.onlineNodes()) != nil {
		t.Fatal("pc tools still offered after the node went offline")
	}
}
