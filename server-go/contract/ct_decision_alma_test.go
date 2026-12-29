//go:build decisioncontract && (linux || darwin)

package contract

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/mcpclient"
)

// Exercise the production Alma client with a temporary, single-server config.
func checkAlmaMCP(t *testing.T, ctx context.Context, bin, file string, wait func(...string) map[string]string, call func(string, string, string) (int, []byte)) {
	t.Helper()
	dir := t.TempDir()
	config := filepath.Join(dir, "mcp.json")
	const name = "alma-ask-human"
	cfg, err := json.Marshal(map[string]any{"mcpServers": map[string]any{name: map[string]any{"command": bin, "env": map[string]string{"HOME": dir, "ALMA_DECISION_DISCOVERY_FILE": file}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, cfg, 0600); err != nil {
		t.Fatal(err)
	}
	m := &mcpclient.Manager{ConfigPath: config}
	defer m.StopAll()
	m.Initialize(ctx)
	run := func(ctx context.Context, label string) <-chan string {
		done := make(chan string, 1)
		go func() {
			arg := jsonx.NewObject()
			arg.Set("title", label)
			arg.Set("question", "contract")
			result, err := m.CallTool(mcpclient.WithThreadID(ctx, "thread-"+label), name, "ask_human", arg, true)
			if err != nil {
				done <- "error"
				return
			}
			obj, ok := jsonx.AsObject(result)
			if !ok {
				done <- "missing result"
				return
			}
			structured, ok := jsonx.AsObject(obj.Val("structuredContent"))
			if !ok || structured.Val("status") != "answered" || structured.Val("free_text") != label {
				done <- "bad result"
				return
			}
			done <- "ok"
		}()
		return done
	}
	cancelCtx, stop := context.WithCancel(ctx)
	defer stop()
	a, b := run(cancelCtx, "stop"), run(ctx, "finish")
	ids := wait("stop", "finish")
	stop()
	wait("finish")
	if status, _ := call("POST", ids["finish"]+"/answer", `{"free_text":"finish"}`); status != 204 {
		t.Fatalf("Alma submit %d", status)
	}
	for ch, want := range map[<-chan string]string{a: "error", b: "ok"} {
		select {
		case got := <-ch:
			if got != want {
				t.Fatalf("Alma got %s, expected %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Alma call still blocked")
		}
	}
	wait()
}
