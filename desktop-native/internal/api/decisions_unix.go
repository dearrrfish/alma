//go:build linux || darwin

package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Only read the instance identity, daemon flag and port. The desktop never needs ask_token.
func ReadDecisionDiscovery(base string) (DecisionDiscovery, error) {
	name, override := os.LookupEnv("ALMA_DECISION_DISCOVERY_FILE")
	if !override {
		dir := os.Getenv("ALMA_DATA_DIR")
		if dir == "" {
			cfg, err := os.UserConfigDir()
			if err != nil {
				return DecisionDiscovery{}, err
			}
			dir = filepath.Join(cfg, "alma")
		}
		name = filepath.Join(dir, "decisions", "instance.json")
	}
	if !filepath.IsAbs(name) || filepath.Clean(name) != name {
		return DecisionDiscovery{}, ErrDecisionUnavailable
	}
	parent, err := os.Lstat(filepath.Dir(name))
	if err != nil || !parent.IsDir() || parent.Mode().Perm() != 0700 || parent.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return DecisionDiscovery{}, ErrDecisionUnavailable
	}
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return DecisionDiscovery{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 4096 {
		return DecisionDiscovery{}, ErrDecisionUnavailable
	}
	st := info.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return DecisionDiscovery{}, ErrDecisionUnavailable
	}
	var d DecisionDiscovery
	dec := json.NewDecoder(io.LimitReader(f, 4097))
	if dec.Decode(&d) != nil || dec.Decode(new(any)) != io.EOF || d.PID <= 0 || d.Port < 1 || d.Port > 65535 || base != "http://127.0.0.1:"+strconv.Itoa(d.Port) || len(d.Instance) != 28 || d.Instance[:4] != "ins_" {
		return DecisionDiscovery{}, ErrDecisionUnavailable
	}
	if _, err := hex.DecodeString(d.Instance[4:]); err != nil {
		return DecisionDiscovery{}, ErrDecisionUnavailable
	}
	return d, nil
}

// Watch registers first. Every connection, including a reconnect, needs an
// authoritative snapshot even if the server has not yet published an event.
func (c *DecisionClient) Watch(ctx context.Context, refresh func(uint64)) error {
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(c.base, "http")+"/ws/decisions", &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: c.headers()})
	if err != nil {
		return ErrDecisionUnavailable
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4096)
	refresh(0)
	for {
		var event struct {
			Instance string `json:"instance_id"`
			Revision uint64 `json:"revision"`
		}
		if err := wsjson.Read(ctx, conn, &event); err != nil || event.Instance != c.instance || event.Revision == 0 {
			return ErrDecisionUnavailable
		}
		refresh(event.Revision)
	}
}
