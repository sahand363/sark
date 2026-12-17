package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sahand363/sark/internal/devices"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/node"
	"github.com/sahand363/sark/internal/store"
)

// pc_* tools: folders (and, if the user allowed it, commands) on the user's
// own PCs running sark desktop in node mode. They are offered only while a
// node is online; every path is checked again on the PC.

var pcToolNames = map[string]bool{"pc_list": true, "pc_read": true, "pc_write": true, "pc_search": true, "pc_run": true}

// onlineNode is a connected node and what it reported.
type onlineNode struct {
	dev   store.Device
	state node.State
}

func (a *Agent) onlineNodes() []onlineNode {
	ds, err := a.st.ListDevices()
	if err != nil {
		return nil
	}
	var out []onlineNode
	for _, d := range ds {
		if d.Kind != devices.KindNode {
			continue
		}
		st := a.Devices.Status(d.ID)
		if !st.Online {
			continue
		}
		n := onlineNode{dev: d}
		_ = json.Unmarshal(st.State, &n.state)
		out = append(out, n)
	}
	return out
}

// nodeTransport serves pc_node providers (llm.NodeTransport).
func (a *Agent) nodeTransport(ref string) (http.RoundTripper, error) {
	id, err := node.ParseRef(ref)
	if err != nil {
		return nil, err
	}
	d, err := a.st.GetDevice(id)
	if err != nil || d.Kind != devices.KindNode {
		return nil, errors.New("the PC for this provider is no longer paired; pair it again in Settings > Browser & PCs")
	}
	if !a.Devices.Online(id) {
		return nil, node.OfflineError(fmt.Sprintf("PC %q", d.Name))
	}
	return &node.Transport{Hub: a.Devices, Device: id}, nil
}

// PCToolDefs returns the pc_* tools for the online nodes (nil when none).
func PCToolDefs(nodes []onlineNode) []llm.ToolDef {
	if len(nodes) == 0 {
		return nil
	}
	pcArg := `"pc":{"type":"string","description":"Which PC (name or id); optional when only one is online"}`
	defs := []llm.ToolDef{
		{Name: "pc_list", Description: "List a folder on the user's own PC (only folders the user shared in the sark desktop app). Paths are the PC's absolute paths (e.g. C:\\Users\\me\\Docs\\x) or start with a shared folder's name (Docs/x).",
			Schema: schema(`{"type":"object","properties":{` + pcArg + `,"path":{"type":"string","description":"Folder; empty = first shared folder"}}}`)},
		{Name: "pc_read", Description: "Read a text file on the user's PC (shared folders only, up to 2 MB per call; use offset/limit in bytes for more).",
			Schema: schema(`{"type":"object","properties":{` + pcArg + `,"path":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"}},"required":["path"]}`)},
		{Name: "pc_write", Description: "Write (or append to) a text file on the user's PC, in a folder shared read-write. Creates parent folders.",
			Schema: schema(`{"type":"object","properties":{` + pcArg + `,"path":{"type":"string"},"content":{"type":"string"},"append":{"type":"boolean"}},"required":["path","content"]}`)},
		{Name: "pc_search", Description: "Search file names and contents under a folder on the user's PC (case-insensitive text, or regex:true). glob filters file names (*.txt). Up to 200 hits.",
			Schema: schema(`{"type":"object","properties":{` + pcArg + `,"path":{"type":"string"},"pattern":{"type":"string"},"regex":{"type":"boolean"},"glob":{"type":"string"}}}`)},
	}
	run := false
	for _, n := range nodes {
		if n.state.Run == node.RunAsk || n.state.Run == node.RunAllow {
			run = true
		}
	}
	if run {
		defs = append(defs, llm.ToolDef{Name: "pc_run", Description: "Run a command on the user's PC in a read-write shared folder (Windows: cmd.exe, or shell:\"powershell\"). Not sandboxed; the user may have to approve each command. Timeout default 60 s, max 600 s.",
			Schema: schema(`{"type":"object","properties":{` + pcArg + `,"path":{"type":"string","description":"Working folder"},"command":{"type":"string"},"shell":{"type":"string","enum":["cmd","powershell"]},"timeout_sec":{"type":"integer"}},"required":["command"]}`)})
	}
	return defs
}

// pickNode resolves the pc argument.
func (a *Agent) pickNode(arg string) (onlineNode, error) {
	nodes := a.onlineNodes()
	if len(nodes) == 0 {
		return onlineNode{}, node.OfflineError("the PC")
	}
	arg = strings.TrimSpace(arg)
	if arg == "" {
		if len(nodes) == 1 {
			return nodes[0], nil
		}
		names := make([]string, len(nodes))
		for i, n := range nodes {
			names[i] = fmt.Sprintf("%q (id %d)", n.dev.Name, n.dev.ID)
		}
		return onlineNode{}, errors.New("several PCs are online; pass pc: " + strings.Join(names, ", "))
	}
	for _, n := range nodes {
		if strings.EqualFold(n.dev.Name, arg) || strconv.FormatInt(n.dev.ID, 10) == arg {
			return n, nil
		}
	}
	return onlineNode{}, fmt.Errorf("no online PC called %q", arg)
}

// pcNeedsApproval: writes follow the host approval mode; commands ask unless
// the PC allows them without asking (and the mode is not "approve all").
func (a *Agent) pcNeedsApproval(e *runEnv, name string, args map[string]any) bool {
	mode := e.settings.ApprovalMode
	switch name {
	case "pc_write":
		return mode == "all"
	case "pc_run":
		n, err := a.pickNode(str(args, "pc"))
		if err != nil {
			return false // the call fails anyway
		}
		return n.state.Run != node.RunAllow || mode == "all"
	}
	return false
}

func (a *Agent) pcTool(ctx context.Context, name string, args map[string]any, approved bool) (string, error) {
	n, err := a.pickNode(str(args, "pc"))
	if err != nil {
		return "", err
	}
	id, label := n.dev.ID, fmt.Sprintf("PC %q", n.dev.Name)
	call := func(method string, p, out any) error { return node.Call(ctx, a.Devices, id, label, method, p, out) }
	switch name {
	case "pc_list":
		var r node.ListResult
		if err := call("files.list", node.ListParams{Path: str(args, "path")}, &r); err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s on %s:\n", r.Path, n.dev.Name)
		for _, en := range r.Entries {
			if en.Dir {
				fmt.Fprintf(&b, "  %s/\n", en.Name)
			} else {
				fmt.Fprintf(&b, "  %s  (%d bytes, %s)\n", en.Name, en.Size, time.Unix(en.MTime, 0).Format("2006-01-02 15:04"))
			}
		}
		if len(r.Entries) == 0 {
			b.WriteString("  (empty)\n")
		}
		if r.Truncated {
			b.WriteString("  …(more entries not shown)\n")
		}
		return b.String(), nil
	case "pc_read":
		var r node.ReadResult
		p := node.ReadParams{Path: str(args, "path"), Offset: int64(intArg(args, "offset", 0)), Limit: int64(intArg(args, "limit", 0))}
		if err := call("files.read", p, &r); err != nil {
			return "", err
		}
		if r.Binary {
			return fmt.Sprintf("%s is a binary file (%d bytes); it cannot be shown as text.", r.Path, r.Size), nil
		}
		s := r.Content
		if r.Truncated {
			s += fmt.Sprintf("\n…[file is %d bytes; read more with offset=%d]", r.Size, p.Offset+int64(len(r.Content)))
		}
		return s, nil
	case "pc_write":
		var r node.WriteResult
		app, _ := args["append"].(bool)
		if err := call("files.write", node.WriteParams{Path: str(args, "path"), Content: str(args, "content"), Append: app}, &r); err != nil {
			return "", err
		}
		return fmt.Sprintf("wrote %d bytes to %s on %s", r.Bytes, r.Path, n.dev.Name), nil
	case "pc_search":
		var r node.SearchResult
		rx, _ := args["regex"].(bool)
		if err := call("files.search", node.SearchParams{Path: str(args, "path"), Pattern: str(args, "pattern"), Regex: rx, Glob: str(args, "glob")}, &r); err != nil {
			return "", err
		}
		var b strings.Builder
		for _, h := range r.Hits {
			if h.Line == 0 {
				fmt.Fprintf(&b, "%s\n", h.Path)
			} else {
				fmt.Fprintf(&b, "%s:%d: %s\n", h.Path, h.Line, h.Text)
			}
		}
		if len(r.Hits) == 0 {
			b.WriteString("no matches\n")
		}
		if r.Truncated {
			b.WriteString("…(stopped early; narrow the search)\n")
		}
		return b.String(), nil
	case "pc_run":
		sec := intArg(args, "timeout_sec", node.DefaultRunSec)
		cctx, cancel := context.WithTimeout(ctx, time.Duration(min(max(sec, 1), node.MaxRunSec)+15)*time.Second)
		defer cancel()
		var r node.RunResult
		p := node.RunParams{Path: str(args, "path"), Command: str(args, "command"), Shell: str(args, "shell"), TimeoutSec: sec, Approved: approved}
		if err := node.Call(cctx, a.Devices, id, label, "shell.run", p, &r); err != nil {
			return "", err
		}
		out := r.Output
		if out == "" {
			out = "(no output)"
		}
		if r.TimedOut {
			return out + "\n[killed: timeout]", errors.New("command timed out")
		}
		return out + fmt.Sprintf("\n[exit code %d on %s]", r.ExitCode, n.dev.Name), nil
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

// pcPrompt tells the model which PCs are online and what they share.
func pcPrompt(nodes []onlineNode) string {
	if len(nodes) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## The user's PCs\nThese are the user's own computers (sark desktop), not the host. Use the pc_* tools for them; the host file tools cannot reach them. Only the shared folders below are reachable.\n")
	for _, n := range nodes {
		fmt.Fprintf(&b, "- %q (id %d, %s): ", n.dev.Name, n.dev.ID, n.state.OS)
		if len(n.state.Folders) == 0 {
			b.WriteString("no folders shared")
		}
		for i, f := range n.state.Folders {
			if i > 0 {
				b.WriteString(", ")
			}
			mode := "read-only"
			if f.Write {
				mode = "read-write"
			}
			fmt.Fprintf(&b, "%s (%s)", f.Path, mode)
		}
		switch n.state.Run {
		case node.RunAsk:
			b.WriteString("; pc_run allowed with the user's approval per command")
		case node.RunAllow:
			b.WriteString("; pc_run allowed")
		}
		b.WriteString("\n")
	}
	return b.String()
}
