package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

type DecisionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

type DecisionItem struct {
	RequestID       string           `json:"request_id"`
	Title           string           `json:"title"`
	Question        string           `json:"question"`
	Context         string           `json:"context"`
	SourceAgent     string           `json:"source_agent"`
	SessionID       string           `json:"session_id"`
	DefaultOptionID string           `json:"default_option_id"`
	Options         []DecisionOption `json:"options"`
	AllowFreeText   bool             `json:"allow_free_text"`
	MultiSelect     bool             `json:"multi_select"`
	TimeoutSec      int              `json:"timeout_sec"`
	CreatedAt       time.Time        `json:"created_at"`
	ExpiresAt       time.Time        `json:"expires_at"`
}

type DecisionSnapshot struct {
	InstanceID string         `json:"instance_id"`
	Revision   uint64         `json:"revision"`
	Pending    []DecisionItem `json:"pending"`
}

var ErrDecisionUnavailable = errors.New("local desktop decision service unavailable")
var ErrDecisionConflict = errors.New("decision already ended")

// DecisionClient deliberately bypasses the ordinary API client's remote
// transports, replay headers and caches. A credential belongs to one launch.
type DecisionClient struct {
	base, instance, token string
	http                  *http.Client
}

// DecisionDiscovery omits ask_token. Daemon leases bind all four fields.
type DecisionDiscovery struct {
	Instance string `json:"instance_id"`
	Port     int    `json:"port"`
	PID      int    `json:"pid"`
	Daemon   bool   `json:"daemon"`
}

func NewDecisionClient(baseURL, answerToken string) (*DecisionClient, error) {
	if answerToken == "" {
		return nil, ErrDecisionUnavailable
	}
	d, err := ReadDecisionDiscovery(baseURL)
	if err != nil || d.Daemon {
		return nil, ErrDecisionUnavailable
	}
	return decisionClient(baseURL, answerToken, d.Instance, nil), nil
}

// NewDaemonDecisionClient never routes a daemon credential over loopback.
func NewDaemonDecisionClient(base, token string, bound DecisionDiscovery, dial func(context.Context, string, string) (net.Conn, error)) (*DecisionClient, error) {
	if token == "" || !bound.Daemon || dial == nil {
		return nil, ErrDecisionUnavailable
	}
	current, err := ReadDecisionDiscovery(base)
	if err != nil || current != bound {
		return nil, ErrDecisionUnavailable
	}
	return decisionClient(base, token, bound.Instance, dial), nil
}

func decisionClient(base, token, instance string, dial func(context.Context, string, string) (net.Conn, error)) *DecisionClient {
	return &DecisionClient{base: base, instance: instance, token: token, http: &http.Client{
		Transport:     &http.Transport{DialContext: dial, DisableKeepAlives: dial != nil, DisableCompression: true, IdleConnTimeout: 10 * time.Second, ResponseHeaderTimeout: 5 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}
func (c *DecisionClient) InstanceID() string { return c.instance }
func (c *DecisionClient) headers() http.Header {
	return http.Header{"Authorization": {"Bearer " + c.token}, "X-Alma-Decision-Instance": {c.instance}}
}

func (c *DecisionClient) Pending(ctx context.Context) (DecisionSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/decisions/pending", nil)
	if err != nil {
		return DecisionSnapshot{}, ErrDecisionUnavailable
	}
	req.Header = c.headers()
	res, err := c.http.Do(req)
	if err != nil {
		return DecisionSnapshot{}, ErrDecisionUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return DecisionSnapshot{}, ErrDecisionUnavailable
	}
	// 128 x 64 KiB requests plus JSON escaping and service-owned metadata.
	var snap DecisionSnapshot
	decoder := json.NewDecoder(io.LimitReader(res.Body, 52<<20))
	if decoder.Decode(&snap) != nil || decoder.Decode(new(any)) != io.EOF || snap.InstanceID != c.instance || snap.Pending == nil || len(snap.Pending) > 128 {
		return DecisionSnapshot{}, ErrDecisionUnavailable
	}
	seen := make(map[string]bool, len(snap.Pending))
	for _, item := range snap.Pending {
		if !decisionID(item.RequestID) || seen[item.RequestID] || item.ExpiresAt.IsZero() {
			return DecisionSnapshot{}, ErrDecisionUnavailable
		}
		seen[item.RequestID] = true
	}
	return snap, nil
}

func decisionID(id string) bool {
	return id != "" && id != "." && id != ".." && url.PathEscape(id) == id
}

func (c *DecisionClient) Submit(ctx context.Context, id string, ids []string, text string, cancel bool) error {
	if !decisionID(id) {
		return ErrDecisionUnavailable
	}
	action := "cancel"
	var data []byte
	if !cancel {
		action = "answer"
		if ids == nil {
			ids = []string{}
		}
		data, _ = json.Marshal(struct {
			IDs  []string `json:"selected_option_ids"`
			Text string   `json:"free_text"`
		}{ids, text})
	}
	ctx, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/decisions/"+id+"/"+action, bytes.NewReader(data))
	if err != nil {
		return ErrDecisionUnavailable
	}
	req.GetBody = nil
	req.Header = c.headers()
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return ErrDecisionUnavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 204:
		return nil
	case 404, 409:
		return ErrDecisionConflict
	default:
		return ErrDecisionUnavailable
	}
}
