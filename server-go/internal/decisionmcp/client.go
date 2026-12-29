//go:build linux || darwin

package decisionmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/alma/server-go/internal/decision"
)

const maxBody = 64 << 10

var (
	unavailable   = errors.New("Alma decisions unavailable; check the local desktop, version and discovery file")
	invalidResult = errors.New("invalid Alma decision response; no human answer was established")
	tooLarge      = errors.New("decision exceeds 64 KiB; summarize the context and retry")
)

// Use only the desktop data path, without initializing the store or its database drivers.
func desktopDir() string {
	if d, ok := os.LookupEnv("ALMA_DATA_DIR"); ok && d != "" {
		return d
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "alma")
}

func source(req *decision.Request, threadID string) {
	// A shared Alma process can serve many threads. Never infer the thread from its environment.
	switch {
	case strings.TrimSpace(threadID) != "":
		req.SessionID = strings.TrimSpace(threadID)
		req.SourceAgent = "Alma"
	case strings.TrimSpace(os.Getenv("HC_TERMINAL_ID")) != "":
		id := strings.TrimPrefix(strings.TrimSpace(os.Getenv("HC_TERMINAL_ID")), "hc:")
		if id != "" {
			req.SessionID = "hc:" + id
		}
	case strings.TrimSpace(os.Getenv("HERDR_PANE_ID")) != "":
		req.SessionID = strings.TrimSpace(os.Getenv("HERDR_PANE_ID"))
	}
}

// Ask has no shared connection or retry state. A failed POST may already have
// enqueued a question, so never follow redirects or replay it on a new instance.
func Ask(ctx context.Context, raw json.RawMessage, threadID string) (json.RawMessage, error) {
	if len(raw) > maxBody {
		return nil, tooLarge
	}
	input, err := decision.ParseRequest(raw)
	if err != nil {
		return nil, errors.New("invalid ask_human arguments; check title, question, options and timeout_sec")
	}
	source(&input, threadID)
	body, err := json.Marshal(input)
	if err != nil || len(body) > maxBody {
		return nil, tooLarge
	}
	d, err := decision.ReadDiscovery(desktopDir())
	if err != nil {
		return nil, unavailable
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	call := func(ctx context.Context, path string, payload []byte) ([]byte, error) {
		method := http.MethodGet
		if payload != nil {
			method = http.MethodPost
		}
		r, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(d.Port)+path, bytes.NewReader(payload))
		if err != nil {
			return nil, unavailable
		}
		if path != "/api/health" {
			r.Header.Set("X-Alma-Decision-Instance", d.InstanceID)
			r.Header.Set("Authorization", "Bearer "+d.AskToken)
		}
		if payload != nil {
			r.Header.Set("Content-Type", "application/json")
			r.GetBody = nil
		}
		res, err := client.Do(r)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, unavailable
		}
		defer res.Body.Close()
		switch res.StatusCode {
		case http.StatusOK:
		case http.StatusRequestEntityTooLarge:
			return nil, tooLarge
		case http.StatusTooManyRequests:
			return nil, errors.New("Alma decision queue full; wait for pending decisions to finish")
		default:
			return nil, unavailable
		}
		// JSON encoding may expand a full-size text answer (e.g. HTML escapes).
		data, err := io.ReadAll(io.LimitReader(res.Body, 8*maxBody+1))
		if err != nil || len(data) > 8*maxBody {
			return nil, invalidResult
		}
		return data, nil
	}
	probe, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	var health struct {
		Status, GoVersion, Version string
		UID                        *int
		Daemon, VersionMismatch    bool
	}
	data, err := call(probe, "/api/health", nil)
	if err != nil || json.Unmarshal(data, &health) != nil || health.Status != "ok" || health.UID == nil || *health.UID != os.Getuid() || health.Daemon != d.Daemon || (d.Daemon && runtime.GOOS != "linux") || health.VersionMismatch || (health.GoVersion != "" && health.Version != "" && health.GoVersion != health.Version) {
		return nil, unavailable
	}
	var cap struct {
		Version  int    `json:"version"`
		Instance string `json:"instance_id"`
		Online   bool   `json:"desktop_online"`
		Max      int    `json:"max_timeout_sec"`
	}
	data, err = call(probe, "/api/decisions/capabilities", nil)
	stop()
	if err != nil || json.Unmarshal(data, &cap) != nil || cap.Version != 1 || cap.Instance != d.InstanceID || !cap.Online || cap.Max < input.TimeoutSec {
		return nil, unavailable
	}
	wait, cancel := context.WithTimeout(ctx, time.Duration(input.TimeoutSec+10)*time.Second)
	defer cancel()
	data, err = call(wait, "/api/decisions/ask", body)
	if err != nil {
		return nil, err
	}
	if !validResult(input, data) {
		return nil, invalidResult
	}
	return json.RawMessage(bytes.TrimSpace(data)), nil
}

func validResult(input decision.Request, data []byte) bool {
	var out struct {
		Status string    `json:"status"`
		IDs    []string  `json:"selected_option_ids"`
		Text   *string   `json:"free_text"`
		Time   time.Time `json:"responded_at"`
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || len(fields) != 4 || json.Unmarshal(data, &out) != nil || out.IDs == nil || out.Text == nil || out.Time.IsZero() || !bytes.HasSuffix(fields["responded_at"], []byte(`Z"`)) {
		return false
	}
	switch out.Status {
	case decision.StatusAnswered:
		seen := map[string]bool{}
		for _, id := range out.IDs {
			if seen[id] || strings.TrimSpace(id) == "" {
				return false
			}
			seen[id] = true
		}
		return input.ValidateAnswer(decision.Answer{SelectedOptionIDs: out.IDs, FreeText: *out.Text}) == nil
	case decision.StatusCancelled:
		return len(out.IDs) == 0 && *out.Text == ""
	case decision.StatusTimeout:
		return *out.Text == "" && ((input.DefaultOptionID == "" && len(out.IDs) == 0) || (input.DefaultOptionID != "" && len(out.IDs) == 1 && out.IDs[0] == input.DefaultOptionID))
	}
	return false
}
