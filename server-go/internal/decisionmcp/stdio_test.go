package decisionmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testAnswer = `{"status":"answered","selected_option_ids":[],"free_text":"private reply","responded_at":"2026-12-27T01:02:15Z"}`

type wireClient struct {
	in    *io.PipeWriter
	lines chan string
	done  chan error
	stop  context.CancelFunc
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v, ok := <-ch:
		if !ok {
			t.Fatal("unexpected end of stream")
		}
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("MCP operation stalled")
	}
	var zero T
	return zero
}

func startWire(t *testing.T, ask askFunc, interval time.Duration) *wireClient {
	t.Helper()
	input, send := io.Pipe()
	read, output := io.Pipe()
	ctx, stop := context.WithCancel(t.Context())
	c := &wireClient{send, make(chan string, 64), make(chan error, 1), stop}
	t.Cleanup(func() {
		stop()
		send.Close()
		read.Close()
	})
	go func() {
		defer close(c.lines)
		s := bufio.NewScanner(read)
		for s.Scan() {
			select {
			case c.lines <- s.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		c.done <- serve(ctx, &mcp.IOTransport{Reader: input, Writer: output}, ask, interval)
	}()
	c.send(t, `"init"`, "initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"wire","version":"1"}}`)
	var init struct {
		Result struct {
			ProtocolVersion string
			Capabilities    struct{ Tools *struct{} }
		}
	}
	c.read(t, &init)
	if init.Result.ProtocolVersion != "2025-06-18" || init.Result.Capabilities.Tools == nil {
		t.Fatal("initialization did not negotiate tools")
	}
	c.send(t, "", "notifications/initialized", `{}`)
	return c
}

func (c *wireClient) send(t *testing.T, id, method, params string) {
	t.Helper()
	if id != "" {
		id = `,"id":` + id
	}
	if _, err := fmt.Fprintf(c.in, `{"jsonrpc":"2.0"%s,"method":%q,"params":%s}`+"\n", id, method, params); err != nil {
		t.Fatal(err)
	}
}

func (c *wireClient) read(t *testing.T, dst any) string {
	t.Helper()
	line := receive(t, c.lines)
	if err := json.Unmarshal([]byte(line), dst); err != nil {
		t.Fatal(err)
	}
	return line
}

func TestStdioContract(t *testing.T) {
	c := startWire(t, func(ctx context.Context, raw json.RawMessage, thread string) (json.RawMessage, error) {
		if thread == "alpha" && string(raw) == `{"question":"private question","allow_free_text":false,"session_id":"model"}` {
			return json.RawMessage(testAnswer), nil
		}
		return nil, errors.New("service unavailable")
	}, progressInterval)
	c.send(t, "1", "tools/list", `{}`)
	var list struct {
		Result struct {
			Tools []struct {
				Name                      string
				InputSchema, OutputSchema struct {
					Required   []string
					Properties map[string]map[string]any
				}
			}
		}
	}
	c.read(t, &list)
	if len(list.Result.Tools) != 1 || list.Result.Tools[0].Name != "ask_human" {
		t.Fatal("expected one ask_human tool")
	}
	tool := list.Result.Tools[0]
	p := tool.InputSchema.Properties
	if len(p) != 10 || !reflect.DeepEqual(tool.InputSchema.Required, []string{"title", "question"}) || p["allow_free_text"]["default"] != true || p["multi_select"]["default"] != false || p["timeout_sec"]["default"] != float64(300) || p["timeout_sec"]["maximum"] != float64(540) {
		t.Fatal("unexpected input schema")
	}
	if !reflect.DeepEqual(tool.OutputSchema.Required, []string{"status", "selected_option_ids", "free_text", "responded_at"}) || len(tool.OutputSchema.Properties) != 4 {
		t.Fatal("unexpected output schema")
	}
	c.send(t, "2", "tools/call", `{"name":"ask_human","_meta":{"thread_id":"alpha"},"arguments":{"question":"private question","allow_free_text":false,"session_id":"model"}}`)
	var success struct {
		ID     int
		Result struct {
			StructuredContent json.RawMessage
			Content           []struct{ Type, Text string }
		}
	}
	line := c.read(t, &success)
	r := success.Result
	if success.ID != 2 || len(r.Content) != 1 || r.Content[0].Type != "text" || r.Content[0].Text != testAnswer || string(r.StructuredContent) != testAnswer || strings.Contains(line, "private question") {
		t.Fatal("unexpected result or argument disclosure")
	}
	c.send(t, "3", "tools/call", `{"name":"ask_human","arguments":{"question":"private question"}}`)
	var failure struct {
		Result struct {
			IsError           bool
			StructuredContent json.RawMessage
			Content           []struct{ Text string }
		}
	}
	line = c.read(t, &failure)
	if !failure.Result.IsError || failure.Result.StructuredContent != nil || len(failure.Result.Content) != 1 || failure.Result.Content[0].Text != "service unavailable" || strings.Contains(line, "private") {
		t.Fatal("tool failure leaked arguments or fabricated an answer")
	}
	c.in.Close()
	if err := receive(t, c.done); err != nil {
		t.Fatal(err)
	}
}

func TestStdioConcurrentCancellation(t *testing.T) {
	started := make(chan string, 2)
	ended := make(chan string, 2)
	release := make(chan struct{})
	c := startWire(t, func(ctx context.Context, raw json.RawMessage, thread string) (json.RawMessage, error) {
		started <- thread
		select {
		case <-ctx.Done():
			ended <- thread
			return nil, ctx.Err()
		case <-release:
			return json.RawMessage(testAnswer), nil
		}
	}, progressInterval)
	for _, id := range []string{"alpha", "beta"} {
		c.send(t, `"`+id+`"`, "tools/call", `{"name":"ask_human","arguments":{},"_meta":{"thread_id":"`+id+`"}}`)
		if receive(t, started) != id {
			t.Fatal("crossed thread metadata")
		}
	}
	c.send(t, "", "notifications/cancelled", `{"requestId":"alpha","reason":"private reason"}`)
	if receive(t, ended) != "alpha" {
		t.Fatal("wrong request cancelled")
	}
	close(release)
	for {
		var response struct {
			ID     string
			Result struct{ StructuredContent json.RawMessage }
		}
		line := c.read(t, &response)
		if strings.Contains(line, "private reason") {
			t.Fatal("cancel reason disclosed")
		}
		if response.ID == "beta" {
			if string(response.Result.StructuredContent) != testAnswer {
				t.Fatal("sibling failed")
			}
			break
		}
		if response.ID != "alpha" || response.Result.StructuredContent != nil {
			t.Fatal("unexpected cancellation result")
		}
	}
}

func TestStdioDisconnect(t *testing.T) {
	for _, mode := range []string{"EOF", "signal", "invalid frame"} {
		t.Run(mode, func(t *testing.T) {
			started, ended := make(chan struct{}, 2), make(chan struct{}, 2)
			c := startWire(t, func(ctx context.Context, raw json.RawMessage, thread string) (json.RawMessage, error) {
				started <- struct{}{}
				<-ctx.Done()
				ended <- struct{}{}
				return nil, ctx.Err()
			}, progressInterval)
			for _, id := range []string{"1", "2"} {
				c.send(t, id, "tools/call", `{"name":"ask_human","arguments":{}}`)
				receive(t, started)
			}
			switch mode {
			case "EOF":
				c.in.Close()
			case "signal":
				c.stop()
			case "invalid frame":
				io.WriteString(c.in, "!private-malformed\n")
			}
			if err := receive(t, c.done); err != nil && mode != "invalid frame" {
				t.Fatal(err)
			}
			if len(ended) != 2 {
				t.Fatal("server exited before all requests released")
			}
		})
	}
}

func TestStdioProgress(t *testing.T) {
	release := make(chan struct{})
	c := startWire(t, func(ctx context.Context, raw json.RawMessage, thread string) (json.RawMessage, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return json.RawMessage(testAnswer), nil
		}
	}, 5*time.Millisecond)
	c.send(t, "7", "tools/call", `{"name":"ask_human","arguments":{"title":"private"},"_meta":{"progressToken":0}}`)
	for i := 1; i <= 2; i++ {
		var msg struct {
			Method string
			Params struct {
				ProgressToken any
				Progress      int
			}
		}
		line := c.read(t, &msg)
		if msg.Method != "notifications/progress" || msg.Params.ProgressToken != float64(0) || msg.Params.Progress != i || strings.Contains(line, "private") {
			t.Fatal("invalid progress")
		}
	}
	close(release)
	for {
		var msg struct{ ID int }
		c.read(t, &msg)
		if msg.ID == 7 {
			break
		}
	}
	time.Sleep(20 * time.Millisecond)
	c.send(t, "8", "ping", `{}`)
	var pong struct{ ID int }
	c.read(t, &pong)
	if pong.ID != 8 {
		t.Fatal("progress continued after completion")
	}
}
