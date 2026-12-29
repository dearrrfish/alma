package mcpclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

// serveDecisionMCP is the fake local decision Adapter: ask_human echoes the
// params it was called with, so a test sees exactly what Go sent (_meta
// included); args.wait_ms makes a call wait, and args.tag names the marker
// files a cancellation or a finished call leaves in MCP_TEST_MARKER.
func serveDecisionMCP() {
	marker := os.Getenv("MCP_TEST_MARKER")
	var mu sync.Mutex
	tags := map[string]string{} // request id → args.tag
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	send := func(v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		os.Stdout.Write(append(b, '\n'))
		mu.Unlock()
	}
	reply := func(id any, result any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	mark := func(name string) {
		if marker != "" {
			_ = os.WriteFile(filepath.Join(marker, name), []byte("1"), 0o644)
		}
	}
	for in.Scan() {
		var msg struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		if msg.Method == "notifications/cancelled" {
			var p struct {
				RequestID any `json:"requestId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			tag := tags[fmt.Sprint(p.RequestID)]
			mu.Unlock()
			mark("cancelled-" + tag)
			continue
		}
		if msg.ID == nil {
			continue
		}
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		switch msg.Method {
		case "initialize":
			reply(msg.ID, map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "alma-ask-human", "version": "1"},
			})
		case "tools/list":
			reply(msg.ID, map[string]any{"tools": []any{
				map[string]any{"name": "ask_human", "description": "Ask the human", "inputSchema": map[string]any{"type": "object"}},
				map[string]any{"name": "echo", "inputSchema": map[string]any{"type": "object"}},
			}})
		case "tools/call":
			// Off the read loop: a waiting call must not stop this server
			// from seeing the cancellation that ends it.
			id, params := msg.ID, string(msg.Params)
			tag, _ := p.Arguments["tag"].(string)
			wait, _ := p.Arguments["wait_ms"].(float64)
			mu.Lock()
			tags[fmt.Sprint(id)] = tag
			mu.Unlock()
			go func() {
				if wait > 0 {
					time.Sleep(time.Duration(wait) * time.Millisecond)
				}
				reply(id, map[string]any{"content": []any{map[string]any{"type": "text", "text": params}}})
				mark("done-" + tag)
			}()
		default:
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}})
		}
	}
}

// newDecisionManager serves mcp.json with the local decision Adapter — a
// symlink named alma-ask-human to this test binary — plus the same fake
// server registered under another name, which must never see a thread id.
func newDecisionManager(t *testing.T, marker string) *Manager {
	t.Helper()
	return newDecisionManagerExtra(t, marker, "")
}

// newDecisionManagerExtra is newDecisionManager with extra config fields on
// the Adapter's own entry (a mixed command+url config, say).
func newDecisionManagerExtra(t *testing.T, marker, extra string) *Manager {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(t.TempDir(), decisionAdapterName)
	if err := os.Symlink(exe, adapter); err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	env := `{"MCP_TEST_SERVER": "decision", "MCP_TEST_MARKER": ` + quote(marker) + `}`
	cfg := `{"mcpServers": {
  "alma-ask-human": {"command": ` + quote(adapter) + `, "env": ` + env + extra + `},
  "lookalike": {"command": ` + quote(exe) + `, "env": ` + env + `}
}}`
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &Manager{ConfigPath: path}
	t.Cleanup(m.StopAll)
	m.Initialize(context.Background())
	for _, name := range []string{decisionAdapterName, "lookalike"} {
		if sv := m.get(name); sv == nil || !sv.initialized {
			t.Fatalf("server %s not initialized: %+v", name, m.View().Status())
		}
	}
	return m
}

// decisionParams is the tools/call params the fake Adapter echoed.
func decisionParams(t *testing.T, res any) *jsonx.Object {
	t.Helper()
	o, ok := jsonx.AsObject(res)
	if !ok {
		t.Fatalf("result = %v", jsonx.MarshalString(res))
	}
	list, _ := o.Val("content").([]any)
	if len(list) != 1 {
		t.Fatalf("content = %v", jsonx.MarshalString(res))
	}
	c, _ := jsonx.AsObject(list[0])
	text, _ := c.Val("text").(string)
	v, err := jsonx.Parse([]byte(text))
	p, ok := jsonx.AsObject(v)
	if err != nil || !ok {
		t.Fatalf("echoed params = %q", text)
	}
	return p
}

func decisionMeta(t *testing.T, res any) string {
	t.Helper()
	p := decisionParams(t, res)
	meta, ok := jsonx.AsObject(p.Val("_meta"))
	if !ok {
		if _, has := p.Get("_meta"); has {
			t.Fatalf("_meta is not an object: %s", jsonx.MarshalString(p))
		}
		return ""
	}
	s, _ := meta.Val("thread_id").(string)
	return s
}

// Two threads asking at once over one shared stdio connection each name their
// own thread, and no other server or tool is told a thread at all.
func TestDecisionThreadMetaTwoThreads(t *testing.T) {
	m := newDecisionManager(t, "")
	ctx := context.Background()
	args := jsonx.NewObject()
	args.Set("title", "which way")
	args.Set("tag", "ask")

	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for i := 0; i < 8; i++ {
		want := "th-1"
		if i%2 == 1 {
			want = "th-2"
		}
		wg.Add(1)
		go func(want string) {
			defer wg.Done()
			a := jsonx.NewObject()
			a.Set("title", "which way")
			a.Set("thread", want)
			res, err := m.CallTool(WithThreadID(ctx, want), decisionAdapterName, decisionToolName, a, true)
			if err != nil {
				errs <- fmt.Sprintf("%s: %v", want, err)
				return
			}
			p := decisionParams(t, res)
			meta, _ := jsonx.AsObject(p.Val("_meta"))
			if meta == nil || meta.Val("thread_id") != want {
				errs <- fmt.Sprintf("%s got _meta %s", want, jsonx.MarshalString(p.Val("_meta")))
				return
			}
			if p.Val("arguments").(*jsonx.Object).Val("thread") != want {
				errs <- fmt.Sprintf("%s got arguments %s", want, jsonx.MarshalString(p.Val("arguments")))
			}
		}(want)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}

	// Another tool on the Adapter, and another server, never get a thread id.
	res, err := m.CallTool(WithThreadID(ctx, "th-1"), decisionAdapterName, "echo", args, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := decisionMeta(t, res); got != "" {
		t.Errorf("the Adapter's echo got thread %q", got)
	}
	res, err = m.CallTool(WithThreadID(ctx, "th-1"), "lookalike", decisionToolName, args, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := decisionMeta(t, res); got != "" {
		t.Errorf("another server named lookalike got thread %q", got)
	}
	// A call with no thread named sends no _meta at all.
	res, err = m.CallTool(ctx, decisionAdapterName, decisionToolName, args, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := decisionParams(t, res).Get("_meta"); has {
		t.Errorf("a call with no thread named sent _meta")
	}
}

func TestIsDecisionAdapter(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
		want bool
	}{
		{decisionAdapterName, `{"command":"/opt/alma/bin/alma-ask-human"}`, true},
		{decisionAdapterName, `{"command":"alma-ask-human"}`, false},                 // not an absolute path
		{decisionAdapterName, `{"command":"./bin/alma-ask-human"}`, false},           // relative
		{decisionAdapterName, `{"command":"/opt/alma/bin/alma-ask-human-2"}`, false}, // another binary
		{decisionAdapterName, `{"command":"/opt/alma/bin/node","args":["alma-ask-human"]}`, false},
		{decisionAdapterName, `{"url":"https://example.com/mcp"}`, false},                   // remote
		{decisionAdapterName, `{"command":""}`, false},                                      // not a command
		{"alma-ask-human-2", `{"command":"/opt/alma/bin/alma-ask-human"}`, false},           // other registration name
		{"Ask Human", `{"command":"/opt/alma/bin/alma-ask-human"}`, false},                  // other registration name
		{"other", `{"command":"/opt/alma/bin/other"}`, false},                               // nothing about it
		{decisionAdapterName, `{"command":"/opt/alma/ask-human/bin/alma-ask-human"}`, true}, // directory name is not the gate
		// Mixed and remote-typed configs never qualify, even with the name
		// and the absolute path right.
		{decisionAdapterName, `{"command":"/opt/alma/bin/alma-ask-human","url":"https://example.com/mcp"}`, false},
		{decisionAdapterName, `{"command":"/opt/alma/bin/alma-ask-human","transport":"sse"}`, false},
		{decisionAdapterName, `{"command":"/opt/alma/bin/alma-ask-human","transport":"streamable-http"}`, false},
		{decisionAdapterName, `{"command":"/opt/alma/bin/alma-ask-human","type":"http"}`, false},
		{decisionAdapterName, `{"command":"/opt/alma/bin/alma-ask-human","type":"stdio"}`, true},
		{decisionAdapterName, `{"command":"/opt/alma/bin/alma-ask-human","url":""}`, false},
	}
	for _, c := range cases {
		v, err := jsonx.Parse([]byte(c.cfg))
		if err != nil {
			t.Fatal(err)
		}
		cfg, ok := jsonx.AsObject(v)
		if !ok {
			t.Fatal(c.cfg)
		}
		if got := isDecisionAdapter(c.name, cfg); got != c.want {
			t.Errorf("isDecisionAdapter(%q, %s) = %v, want %v", c.name, c.cfg, got, c.want)
		}
	}
}

// A mixed config — the Adapter's command plus a url or a remote transport —
// is not the decision Adapter: it gets no thread id, and its call is not
// cancellable either (isDecisionCall says no).
func TestDecisionMixedConfigNoThread(t *testing.T) {
	for _, extra := range []string{
		`,"url":"https://example.com/mcp"`,
		`,"transport":"sse"`,
		`,"type":"http"`,
	} {
		m := newDecisionManagerExtra(t, "", extra)
		args := jsonx.NewObject()
		args.Set("title", "which way")
		res, err := m.CallTool(WithThreadID(context.Background(), "th-1"), decisionAdapterName, decisionToolName, args, true)
		if err != nil {
			t.Fatalf("%s: %v", extra, err)
		}
		if got := decisionMeta(t, res); got != "" {
			t.Errorf("%s: thread %q was sent with a mixed config", extra, got)
		}
		if m.isDecisionCall(decisionAdapterName, decisionToolName) {
			t.Errorf("%s: a mixed config is treated as the decision Adapter", extra)
		}
		m.StopAll()
	}
}

func waitMarker(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no marker %s", filepath.Base(path))
}

// Node's bridge request being dropped cancels the decision call on the
// Adapter; any other call keeps the old semantics and runs to its result.
func TestBridgeDecisionCallAbort(t *testing.T) {
	marker := t.TempDir()
	m := newDecisionManager(t, marker)
	srv := httptest.NewServer(http.HandlerFunc(m.ServeBridge))
	defer srv.Close()

	post := func(body string, after time.Duration) error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "POST", srv.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(after, cancel)
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			res.Body.Close()
		}
		return err
	}

	// The agent stopped: Node drops its bridge request, and the Adapter hears
	// notifications/cancelled instead of waiting for a human nobody sees.
	if err := post(`{"op":"callTool","serverName":"alma-ask-human","toolName":"ask_human","args":{"tag":"decision","wait_ms":30000}}`, 200*time.Millisecond); err == nil {
		t.Fatal("the dropped request answered")
	}
	waitMarker(t, filepath.Join(marker, "cancelled-decision"))

	// The Adapter's other tools and other servers are not cancelled: the call
	// still finishes on the server side after Node's socket is gone.
	if err := post(`{"op":"callTool","serverName":"alma-ask-human","toolName":"echo","args":{"tag":"echo","wait_ms":400}}`, 100*time.Millisecond); err == nil {
		t.Fatal("the dropped echo request answered")
	}
	waitMarker(t, filepath.Join(marker, "done-echo"))
	if err := post(`{"op":"callTool","serverName":"lookalike","toolName":"ask_human","args":{"tag":"other","wait_ms":400}}`, 100*time.Millisecond); err == nil {
		t.Fatal("the dropped lookalike request answered")
	}
	waitMarker(t, filepath.Join(marker, "done-other"))
	time.Sleep(300 * time.Millisecond) // a late cancel notification would land by now
	for _, tag := range []string{"echo", "other"} {
		if _, err := os.Stat(filepath.Join(marker, "cancelled-"+tag)); err == nil {
			t.Errorf("a non-decision call was cancelled: %s", tag)
		}
	}
}
