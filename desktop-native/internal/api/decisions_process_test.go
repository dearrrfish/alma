//go:build decisioncontract && (linux || darwin)

package api

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// Real server and adapter, with only the native window replaced by its API.
// The test owns the listener, parent lease, data directory and stdio streams.
func TestDecisionDesktopRoundTrip(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", root+string(os.PathSeparator), "./cmd/alma-server", "./cmd/alma-ask-human")
	build.Dir = "../../../server-go"
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, output)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	token := rand.Text()
	if _, err := fmt.Fprintf(write, "%x\n", sha256.Sum256([]byte(token))); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "instance.json")
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", file)
	env := []string{"HOME=" + root, "PATH=" + root, "ALMA_DATA_DIR=" + root, "XDG_CONFIG_HOME=" + root, "ALMA_DECISION_DISCOVERY_FILE=" + file}
	sock, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	port := sock.Addr().(*net.TCPAddr).Port
	server := exec.CommandContext(ctx, filepath.Join(root, "alma-server"), "serve", "--port", strconv.Itoa(port))
	server.Dir = root
	server.Env = append(env, "ALMA_DECISION_FD=3")
	server.ExtraFiles = []*os.File{read}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	read.Close()
	defer func() { server.Process.Signal(syscall.SIGTERM); server.Wait() }()
	wait := func(condition func() bool) {
		t.Helper()
		for !condition() {
			select {
			case <-time.After(20 * time.Millisecond):
			case <-ctx.Done():
				t.Fatal("timed out waiting for isolated service")
			}
		}
	}
	var d struct {
		Port, PID int
		AskToken  string `json:"ask_token"`
	}
	wait(func() bool {
		body, err := os.ReadFile(file)
		return err == nil && json.Unmarshal(body, &d) == nil && d.PID == server.Process.Pid
	})
	base := "http://127.0.0.1:" + strconv.Itoa(d.Port)
	c, err := NewDecisionClient(base, token)
	if err != nil {
		t.Fatal(err)
	}
	wait(func() bool {
		r, _ := http.NewRequestWithContext(ctx, "GET", base+"/api/health", nil)
		res, err := c.http.Do(r)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	})
	revisions := make(chan uint64, 32)
	watch := func() func() {
		t.Helper()
		sub, closeSub := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = c.Watch(sub, func(rev uint64) { revisions <- rev }) }()
		select {
		case rev := <-revisions:
			if rev != 0 {
				t.Fatal("subscription did not start with snapshot")
			}
		case <-done:
			t.Fatal("watch failed")
		case <-ctx.Done():
			t.Fatal("watch timeout")
		}
		return func() { closeSub(); <-done }
	}
	stop := watch()
	wait(func() bool {
		r, _ := http.NewRequestWithContext(ctx, "GET", base+"/api/decisions/capabilities", nil)
		r.Header.Set("Authorization", "Bearer "+d.AskToken)
		r.Header.Set("X-Alma-Decision-Instance", c.InstanceID())
		res, err := c.http.Do(r)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		var v struct {
			Online bool `json:"desktop_online"`
		}
		return json.NewDecoder(res.Body).Decode(&v) == nil && v.Online
	})
	adapter := exec.CommandContext(ctx, filepath.Join(root, "alma-ask-human"))
	adapter.Dir = root
	adapter.Env = env
	in, err := adapter.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := adapter.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); adapter.Wait() }()
	scanner := bufio.NewScanner(out)
	receive := func(id int) string {
		t.Helper()
		for scanner.Scan() {
			var msg struct {
				ID     int
				Result struct {
					Structured struct {
						Status string `json:"status"`
					} `json:"structuredContent"`
				}
			}
			if json.Unmarshal(scanner.Bytes(), &msg) != nil {
				t.Fatal("invalid protocol output")
			}
			if msg.ID == id {
				return msg.Result.Structured.Status
			}
		}
		t.Fatal("missing result")
		return ""
	}
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"desktop-test","version":"1"}}}`)
	receive(1)
	fmt.Fprintln(in, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`)
	for id := 2; id <= 3; id++ {
		fmt.Fprintf(in, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"method\":\"tools/call\",\"params\":{\"name\":\"ask_human\",\"arguments\":{\"title\":\"question%d\",\"question\":\"choose\"}}}\n", id, id)
		select {
		case rev := <-revisions:
			if rev != uint64(id-1) {
				t.Fatal("wrong revision")
			}
		case <-ctx.Done():
			t.Fatal("no event")
		}
	}
	stop()
	restartStop := watch()
	defer restartStop()
	snap, err := c.Pending(ctx)
	if err != nil || len(snap.Pending) != 2 || snap.Pending[0].Title != "question2" || snap.Pending[1].Title != "question3" {
		t.Fatal("reconnect lost pending work")
	}
	first, second := snap.Pending[0].RequestID, snap.Pending[1].RequestID
	if err := c.Submit(ctx, second, nil, "answer", false); err != nil || receive(3) != "answered" {
		t.Fatal("second request not answered")
	}
	if err := c.Submit(ctx, second, nil, "late", false); err != ErrDecisionConflict {
		t.Fatal("expected stale submission conflict")
	}
	snap, err = c.Pending(ctx)
	if err != nil || len(snap.Pending) != 1 || snap.Pending[0].RequestID != first {
		t.Fatal("submission crossed cards")
	}
	if err := c.Submit(ctx, first, nil, "", true); err != nil || receive(2) != "cancelled" {
		t.Fatal("explicit cancellation failed")
	}
	snap, err = c.Pending(ctx)
	if err != nil || len(snap.Pending) != 0 {
		t.Fatal("queue not empty")
	}
}
