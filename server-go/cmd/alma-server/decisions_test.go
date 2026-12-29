//go:build linux || darwin

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestDecisionDisabledStartup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		daemon bool
		routes string
	}{{"daemon", true, ""}, {"off", false, "off"}, {"other group", false, "health"}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "discovery.json")
			t.Setenv("ALMA_DECISION_DISCOVERY_FILE", file)
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			defer r.Close()
			if _, err := fmt.Fprintf(w, "%x\n", sha256.Sum256([]byte(rand.Text()))); err != nil {
				t.Fatal(err)
			}
			fd, err := syscall.Dup(int(r.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("ALMA_DECISION_FD", strconv.Itoa(fd))
			svc, stop := openDecisions(tc.daemon, tc.routes, dir, 23001)
			defer stop()
			if svc != nil {
				t.Fatal("disabled service started")
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatal("published disabled service")
			}
			var st syscall.Stat_t
			if syscall.Fstat(fd, &st) != syscall.EBADF {
				t.Fatal("inherited pipe left open")
			}
		})
	}
}
