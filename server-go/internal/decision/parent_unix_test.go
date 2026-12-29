//go:build linux || darwin

package decision

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoveryLease(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "instance.json")
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", name)
	token := rand.Text()
	open := func() (*Service, func(), error) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { w.Close() })
		if _, err := fmt.Fprintf(w, "%x\n", sha256.Sum256([]byte(token))); err != nil {
			t.Fatal(err)
		}
		return openPipe(r, dir, 23002)
	}
	s, stop, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	d, err := ReadDiscovery(dir)
	if err != nil || d.AskToken != s.AskToken() || d.InstanceID != s.InstanceID() || d.Port != 23002 || s.DesktopToken() != "" {
		t.Fatal("bad discovery or desktop secret retained")
	}
	b, err := os.ReadFile(name)
	if err != nil || bytes.Contains(b, []byte(token)) || bytes.Contains(b, []byte(fmt.Sprintf("%x", sha256.Sum256([]byte(token))))) {
		t.Fatal("unsafe discovery")
	}
	if _, closeSecond, err := open(); err == nil {
		closeSecond()
		t.Fatal("another publisher claimed a live directory")
	}
	stop()
	stop()
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatal("file left after close")
	}
	second, end, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	if second.AskToken() == d.AskToken || second.InstanceID() == d.InstanceID {
		t.Fatal("instance identity reused")
	}
	replacement := filepath.Join(dir, "replacement")
	if err := os.WriteFile(replacement, b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, name); err != nil {
		t.Fatal(err)
	}
	end()
	if got, err := ReadDiscovery(dir); err != nil || got != d {
		t.Fatal("cleanup removed another publisher's record")
	}
}

func TestDiscoveryRefusesUnsafeFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "decisions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "instance.json")
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", name)
	s := NewService()
	defer s.Close()
	cleanup, err := publishDiscovery(root, Discovery{InstanceID: s.InstanceID(), Port: 23001, AskToken: s.AskToken(), PID: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	refuse := func() {
		t.Helper()
		if _, err := ReadDiscovery(root); err == nil {
			t.Fatal("unsafe discovery accepted")
		}
	}
	if err := os.Chmod(name, 0644); err != nil {
		t.Fatal(err)
	}
	refuse()
	if err := os.Chmod(name, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	refuse()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(name, link); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{link, "", "relative", filepath.Join(dir, "missing")} {
		t.Setenv("ALMA_DECISION_DISCOVERY_FILE", invalid)
		refuse()
	}
}

func TestParentRefusesMalformedLease(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	if s, stop, err := openPipe(r, t.TempDir(), 23001); err == nil || s != nil {
		stop()
		t.Fatal("accepted empty pipe")
	}
}
