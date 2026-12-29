//go:build decisionbundle

package sidecar

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Only run in the disposable, network-isolated bundle described in scripts/ask-human.
func TestDecisionDaemonBundle(t *testing.T) {
	if exe, _ := os.Executable(); exe != "/bundle/alma" || os.Geteuid() != 0 || os.Getenv("HOME") != "/work" {
		t.Fatal("requires the isolated bundle fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	const base = "http://127.0.0.1:35482"
	const discovery = "/work/data/decisions/instance.json"
	server := exec.CommandContext(ctx, "/bundle/alma-server/go/alma-server", "serve", "--daemon", "--port", "35482", "--data-dir", "/work/data")
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { server.Process.Kill(); server.Wait() }()
	wait := func(stage string, ready func() bool) {
		t.Helper()
		for !ready() {
			select {
			case <-ctx.Done():
				t.Fatal(stage)
			case <-time.After(40 * time.Millisecond):
			}
		}
	}
	wait("health", func() bool {
		h, ok := ProbeHealth(ctx, base)
		return ok && h.Daemon && h.Status == "ok"
	})
	var previous string
	for round := 0; round < 2; round++ {
		lease, release := context.WithCancel(ctx)
		defer release()
		s := &Server{Daemon: true, BaseURL: base, Port: 35482}
		s.AttachDaemonDecisions(lease)
		wait("private handshake", func() bool { return s.DecisionAccess().lease != nil })
		access := s.DecisionAccess()
		client, err := access.Client(base)
		if err != nil || client.InstanceID() == previous {
			t.Fatal("missing lease or reused instance")
		}
		previous = client.InstanceID()
		ready := make(chan struct{}, 1)
		go client.Watch(lease, func(uint64) {
			select {
			case ready <- struct{}{}:
			default:
			}
		})
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("private watch")
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", base+"/api/decisions/pending", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatal("public desktop route")
		}
		cmd := exec.CommandContext(ctx, "/bundle/adapter")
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
		scan := bufio.NewScanner(out)
		fmt.Fprintln(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"bundle","version":"1"}}}`)
		if !scan.Scan() {
			t.Fatal("initialize")
		}
		fmt.Fprintln(in, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`)
		fmt.Fprintln(in, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask_human","arguments":{"title":"Bundle","question":"Proceed?","allow_free_text":true,"timeout_sec":15}}}`)
		var id string
		wait("adapter enqueue", func() bool {
			snap, err := client.Pending(ctx)
			if err != nil {
				t.Fatal("private snapshot")
			}
			if len(snap.Pending) != 1 {
				return false
			}
			id = snap.Pending[0].RequestID
			return true
		})
		if round == 0 {
			if err := client.Submit(ctx, id, nil, "confirmed", false); err != nil {
				t.Fatal(err)
			}
		} else {
			release()
		}
		var reply struct {
			ID     int
			Result struct {
				IsError           bool
				StructuredContent struct {
					Status string
					Text   string `json:"free_text"`
				}
			}
		}
		if !scan.Scan() || json.Unmarshal(scan.Bytes(), &reply) != nil || reply.ID != 2 {
			t.Fatal("invalid adapter reply")
		}
		answer := reply.Result.StructuredContent
		if round == 0 && (answer.Status != "answered" || answer.Text != "confirmed") || round == 1 && (!reply.Result.IsError || answer.Status != "") {
			t.Fatal("incorrect result or false authorization")
		}
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		release()
		wait("discovery cleanup", func() bool { _, err := os.Stat(discovery); return os.IsNotExist(err) })
		if _, err := client.Pending(ctx); err == nil {
			t.Fatal("stale desktop retained access")
		}
	}
}
