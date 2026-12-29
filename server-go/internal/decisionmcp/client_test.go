//go:build linux || darwin

package decisionmcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/decision"
)

func TestAdapterDiscoveryAndNoReplay(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "instance.json")
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", file)
	t.Setenv("HC_TERMINAL_ID", "hc:pane2")
	t.Setenv("HERDR_PANE_ID", "old")
	var posts, redirected atomic.Int32
	const id = "ins_0123456789abcdef01234567"
	const raw = `{"title":"private","question":"private","timeout_sec":2}`
	run := func(mode, thread string) error {
		token := rand.Text()
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/health" {
				if r.Header.Get("Authorization") != "" {
					t.Error("token sent to health")
				}
				fmt.Fprintf(w, `{"status":"ok","uid":%d,"daemon":%t,"versionMismatch":%t}`, os.Getuid(), mode == "daemon" || mode == "leased", mode == "mismatch")
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-Alma-Decision-Instance") != id {
				t.Error("incorrect discovery")
				w.WriteHeader(401)
				return
			}
			switch r.URL.Path {
			case "/api/decisions/capabilities":
				version := 1
				if mode == "version" {
					version = 2
				}
				instance := id
				if mode == "stale" {
					instance = "old"
				}
				fmt.Fprintf(w, `{"version":%d,"instance_id":%q,"desktop_online":%t,"max_timeout_sec":540}`, version, instance, mode != "offline")
			case "/api/decisions/ask":
				posts.Add(1)
				var q decision.Request
				if json.NewDecoder(r.Body).Decode(&q) != nil {
					t.Error("invalid body")
				}
				if thread != "" && (q.SessionID != thread || q.SourceAgent != "Alma") || thread == "" && q.SessionID != "hc:pane2" {
					t.Error("wrong source")
				}
				switch mode {
				case "lost":
					c, _, _ := w.(http.Hijacker).Hijack()
					c.Close()
				case "redirect":
					http.Redirect(w, r, "/redirect", 307)
				case "bad":
					fmt.Fprint(w, `{"status":"answered","selected_option_ids":[],"free_text":"","responded_at":"2026-12-27T00:00:00Z"}`)
				default:
					fmt.Fprint(w, `{"status":"answered","selected_option_ids":[],"free_text":"yes","responded_at":"2026-12-27T00:00:00Z"}`)
				}
			default:
				redirected.Add(1)
			}
		}))
		defer h.Close()
		data, _ := json.Marshal(decision.Discovery{InstanceID: id, Port: h.Listener.Addr().(*net.TCPAddr).Port, AskToken: token, PID: os.Getpid(), Daemon: mode == "leased" || mode == "wrong-mode"})
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		result, err := Ask(ctx, json.RawMessage(raw), thread)
		if err != nil && (strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "private") || result != nil) {
			t.Fatal("error included credentials, question or answer")
		}
		return err
	}
	for _, mode := range []string{"daemon", "wrong-mode", "mismatch", "stale", "version", "offline"} {
		if run(mode, "") == nil || posts.Load() != 0 {
			t.Fatalf("%s reached ask", mode)
		}
	}
	for _, mode := range []string{"lost", "redirect", "bad"} {
		before := posts.Load()
		if run(mode, "") == nil || posts.Load() != before+1 || redirected.Load() != 0 {
			t.Fatalf("%s: replay or false answer", mode)
		}
	}
	if err := run("leased", "one"); (err == nil) != (runtime.GOOS == "linux") {
		t.Fatalf("unexpected daemon result on %s: %v", runtime.GOOS, err)
	}
	for _, thread := range []string{"", "one", "two"} {
		if err := run("ok", thread); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Ask(t.Context(), json.RawMessage(raw), ""); err == nil {
		t.Fatal("server offline")
	}
}

func TestAdapterTerminalValidation(t *testing.T) {
	input := decision.Request{Options: []decision.Option{{ID: "a", Label: "A"}}, DefaultOptionID: "a"}
	for _, test := range []struct {
		status, ids string
		valid       bool
	}{{"timeout", `["a"]`, true}, {"timeout", `[]`, false}, {"cancelled", `[]`, true}, {"cancelled", `["a"]`, false}, {"answered", `["a"]`, true}, {"answered", `["b"]`, false}, {"answered", `["a","a"]`, false}, {"answered", `null`, false}, {"unknown", `[]`, false}} {
		data := fmt.Sprintf(`{"status":%q,"selected_option_ids":%s,"free_text":"","responded_at":"2026-12-27T00:00:00Z"}`, test.status, test.ids)
		if validResult(input, []byte(data)) != test.valid {
			t.Errorf("wrong result validation: %s", data)
		}
	}
}
