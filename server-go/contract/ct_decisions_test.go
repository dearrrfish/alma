//go:build decisioncontract && (linux || darwin)

package contract

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/yetone/alma/server-go/internal/decision"
)

// This contract owns its server and credentials. Never target a running user instance.
func TestDecisionProcess(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "alma-server")
	if output, err := exec.Command("go", "build", "-o", bin, "../cmd/alma-server").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, output)
	}
	adapter := filepath.Join(root, "alma-ask-human")
	if output, err := exec.Command("go", "build", "-o", adapter, "../cmd/alma-ask-human").CombinedOutput(); err != nil {
		t.Fatalf("adapter build: %v %s", err, output)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	dir := filepath.Join(root, "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "instance.json")
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", file)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	desktop := rand.Text()
	if _, err := fmt.Fprintf(write, "%x\n", sha256.Sum256([]byte(desktop))); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, bin, "serve", "--port", strconv.Itoa(port), "--data-dir", root)
	cmd.Dir = root
	cmd.Env = []string{"HOME=" + root, "XDG_CONFIG_HOME=" + root, "ALMA_DECISION_DISCOVERY_FILE=" + file, "ALMA_DECISION_FD=3", "PATH=" + root}
	cmd.ExtraFiles = []*os.File{read}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	read.Close()
	defer func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait() }()
	var d decision.Discovery
	eventually := func(test func() bool) {
		t.Helper()
		for !test() {
			select {
			case <-ctx.Done():
				t.Fatal("decision process condition timed out")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	eventually(func() bool { d, err = decision.ReadDiscovery(root); return err == nil })
	if d.PID != cmd.Process.Pid || d.Port <= port || d.Port > port+100 {
		t.Fatal("discovery did not follow bound port")
	}
	addr := "127.0.0.1:" + strconv.Itoa(d.Port)
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	type reply struct {
		code int
		body []byte
	}
	call := func(method, path, token, body string) reply {
		r, err := http.NewRequestWithContext(ctx, method, "http://"+addr+"/api/decisions/"+path, strings.NewReader(body))
		if err != nil {
			return reply{}
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Alma-Decision-Instance", d.InstanceID)
		if method == "KEYED" {
			r.Method = "POST"
			r.Header.Set("X-Alma-Idempotency-Key", "decision-contract")
		}
		resp, err := client.Do(r)
		if err != nil {
			return reply{}
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return reply{resp.StatusCode, data}
	}
	const question = `{"title":"contract","question":"continue?"}`
	if r := call("POST", "ask", d.AskToken, question); r.code != 503 {
		t.Fatalf("offline ask = %d", r.code)
	}
	ws, _, err := websocket.Dial(ctx, "ws://"+addr+"/ws/decisions", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer " + desktop}, "X-Alma-Decision-Instance": {d.InstanceID}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	eventually(func() bool {
		var c struct {
			Online  bool `json:"desktop_online"`
			Version int  `json:"version"`
		}
		r := call("GET", "capabilities", d.AskToken, "")
		return r.code == 200 && json.Unmarshal(r.body, &c) == nil && c.Online && c.Version == 1
	})
	if r := call("KEYED", "ask", d.AskToken, question); r.code != 400 {
		t.Fatalf("keyed request = %d", r.code)
	}
	// Discovery and decision sockets come up before the main service is ready.
	eventually(func() bool {
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/api/health", nil)
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == 200
	})
	checkDecisionAdapters(t, ctx, adapter, file, func(method, path, body string) (int, []byte) {
		r := call(method, path, desktop, body)
		return r.code, r.body
	})
	results := make(chan reply, 2)
	ask := func() string {
		go func() { results <- call("POST", "ask", d.AskToken, question) }()
		for {
			var ev decision.Event
			if err := wsjson.Read(ctx, ws, &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Type == decision.EventCreated {
				var snapshot decision.Snapshot
				if json.Unmarshal(call("GET", "pending", desktop, "").body, &snapshot) != nil || len(snapshot.Pending) != 1 || snapshot.Pending[0].RequestID != ev.RequestID {
					continue
				}
				return ev.RequestID
			}
		}
	}
	id := ask()
	if r := call("POST", id+"/answer", desktop, `{"free_text":"confirmed"}`); r.code != 204 {
		t.Fatalf("answer = %d", r.code)
	}
	if r := <-results; r.code != 200 || !strings.Contains(string(r.body), `"free_text":"confirmed"`) {
		t.Fatal("wrong decision response")
	}
	if ask() == id {
		t.Fatal("replayed request")
	}
	interrupted := startDecisionAdapter(t, ctx, adapter, file)
	interrupted.ask(t, 3, "disconnect")
	eventually(func() bool {
		var snapshot decision.Snapshot
		return json.Unmarshal(call("GET", "pending", desktop, "").body, &snapshot) == nil && len(snapshot.Pending) == 2
	})
	write.Close()
	if r := interrupted.receive(t, 3).Result; !r.IsError || r.Structured != nil {
		t.Fatal("lost service must produce a tool error without a human result")
	}
	if r := <-results; r.code != 503 {
		t.Fatalf("lease loss = %d", r.code)
	}
	eventually(func() bool { _, err := os.Stat(file); return os.IsNotExist(err) })
}
