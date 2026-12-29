//go:build decisioncontract && (linux || darwin)

package contract

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/decision"
)

type adapterMessage struct {
	ID     int `json:"id"`
	Result struct {
		IsError bool `json:"isError"`
		Tools   []struct {
			Name                      string
			InputSchema, OutputSchema map[string]any
		} `json:"tools"`
		Content    []struct{ Text string } `json:"content"`
		Structured map[string]any          `json:"structuredContent"`
	} `json:"result"`
}

type adapterProcess struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	messages chan adapterMessage
}

func (a *adapterProcess) send(t *testing.T, line string) {
	t.Helper()
	if _, err := fmt.Fprintln(a.in, line); err != nil {
		t.Fatal(err)
	}
}
func (a *adapterProcess) receive(t *testing.T, id int) adapterMessage {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case msg, ok := <-a.messages:
			if !ok {
				t.Fatal("adapter closed before response")
			}
			if msg.ID == id {
				return msg
			}
			if msg.ID != 0 && msg.ID != 5 {
				t.Fatalf("unexpected MCP response %d", msg.ID)
			}
		case <-timer.C:
			t.Fatalf("no response for %d", id)
		}
	}
}
func (a *adapterProcess) ask(t *testing.T, id int, label string) {
	t.Helper()
	a.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"ask_human","arguments":{"title":%q,"question":"which?","options":[{"id":%q,"label":"pick"}],"allow_free_text":false},"_meta":{"thread_id":%q}}}`, id, label, label, "thread-"+label))
}
func startDecisionAdapter(t *testing.T, ctx context.Context, bin, file string) *adapterProcess {
	t.Helper()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = filepath.Dir(bin)
	cmd.Env = []string{"HOME=" + cmd.Dir, "ALMA_DECISION_DISCOVERY_FILE=" + file, "HTTP_PROXY=http://127.0.0.1:1"}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	a := &adapterProcess{cmd, in, make(chan adapterMessage, 32)}
	t.Cleanup(func() { in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	go func() {
		defer close(a.messages)
		s := bufio.NewScanner(out)
		s.Buffer(nil, 1<<20)
		for s.Scan() {
			var m adapterMessage
			if json.Unmarshal(s.Bytes(), &m) != nil {
				return
			}
			select {
			case a.messages <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	a.send(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"contract","version":"1"}}}`)
	a.receive(t, 1)
	a.send(t, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`)
	a.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	tools := a.receive(t, 2).Result.Tools
	if len(tools) != 1 || tools[0].Name != "ask_human" || tools[0].InputSchema == nil || tools[0].OutputSchema == nil {
		t.Fatal("missing ask_human schemas")
	}
	return a
}

func checkDecisionAdapters(t *testing.T, ctx context.Context, bin, file string, call func(string, string, string) (int, []byte)) {
	t.Helper()
	wait := func(labels ...string) map[string]string {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			status, data := call("GET", "pending", "")
			var snap decision.Snapshot
			if status != 200 || json.Unmarshal(data, &snap) != nil {
				t.Fatal("snapshot unavailable")
			}
			if len(snap.Pending) == len(labels) {
				ids := map[string]string{}
				for _, item := range snap.Pending {
					if item.SessionID != "thread-"+item.Title {
						t.Fatal("thread crossed calls")
					}
					ids[item.Title] = item.RequestID
				}
				match := true
				for _, l := range labels {
					if ids[l] == "" {
						match = false
					}
				}
				if match {
					return ids
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("queue did not converge to %v", labels)
		return nil
	}
	checkAlmaMCP(t, ctx, bin, file, wait, call)
	a, b := startDecisionAdapter(t, ctx, bin, file), startDecisionAdapter(t, ctx, bin, file)
	a.ask(t, 3, "A")
	wait("A")
	b.ask(t, 3, "B")
	ids := wait("A", "B")
	answer := func(p *adapterProcess, id int, label string) {
		t.Helper()
		status, _ := call("POST", ids[label]+"/answer", fmt.Sprintf(`{"selected_option_ids":[%q]}`, label))
		if status != 204 {
			t.Fatalf("submit %s: %d", label, status)
		}
		r := p.receive(t, id).Result
		var text map[string]any
		if r.IsError || len(r.Content) != 1 || json.Unmarshal([]byte(r.Content[0].Text), &text) != nil || !reflect.DeepEqual(text, r.Structured) || text["status"] != "answered" || !reflect.DeepEqual(text["selected_option_ids"], []any{label}) || text["free_text"] != "" {
			t.Fatalf("wrong MCP result for %s", label)
		}
		if _, err := time.Parse(time.RFC3339, fmt.Sprint(text["responded_at"])); err != nil {
			t.Fatal("missing timestamp")
		}
	}
	answer(b, 3, "B")
	wait("A")
	// SDK notifications can arrive at any time. A must still serve ping
	// without having responded to its outstanding tools/call (id 3).
	a.send(t, `{"jsonrpc":"2.0","id":9,"method":"ping"}`)
	a.receive(t, 9)
	answer(a, 3, "A")
	wait()
	a.ask(t, 4, "keep")
	a.ask(t, 5, "drop")
	ids = wait("keep", "drop")
	a.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":5,"reason":"test"}}`)
	wait("keep")
	answer(a, 4, "keep")
	wait()
	a.send(t, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"ask_human","arguments":{"title":"expiry","question":"wait?","options":[{"id":"hold","label":"Hold"}],"default_option_id":"hold","timeout_sec":1},"_meta":{"thread_id":"thread-expiry"}}}`)
	wait("expiry")
	expired := a.receive(t, 10).Result
	if expired.IsError || expired.Structured["status"] != "timeout" || !reflect.DeepEqual(expired.Structured["selected_option_ids"], []any{"hold"}) {
		t.Fatal("default option was not reported as a timeout")
	}
	wait()
	b.ask(t, 11, "decline")
	decline := wait("decline")["decline"]
	if status, _ := call("POST", decline+"/cancel", ""); status != 204 {
		t.Fatalf("explicit cancel = %d", status)
	}
	cancelled := b.receive(t, 11).Result
	if cancelled.IsError || cancelled.Structured["status"] != "cancelled" || !reflect.DeepEqual(cancelled.Structured["selected_option_ids"], []any{}) {
		t.Fatal("explicit cancel did not reach the original caller")
	}
	wait()
	a.ask(t, 6, "EOF1")
	a.ask(t, 7, "EOF2")
	b.ask(t, 6, "kill")
	wait("EOF1", "EOF2", "kill")
	a.in.Close()
	wait("kill")
	if err := b.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	wait()
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		p := startDecisionAdapter(t, ctx, bin, file)
		p.ask(t, 3, "signal")
		wait("signal")
		if err := p.cmd.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		wait()
	}
}
