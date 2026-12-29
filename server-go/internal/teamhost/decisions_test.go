package teamhost

import (
	"net/http/httptest"
	"testing"
)

func TestDecisionTeamBoundary(t *testing.T) {
	// No backend is configured. Both refusals must precede any proxy call.
	for _, p := range []string{"/api/decisions/ask", "/api/%64ecisions/pending", "/ws/decisions?x=1"} {
		req := httptest.NewRequest("GET", p, nil)
		if p[1:3] == "ws" {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		w := httptest.NewRecorder()
		new(listener).ServeHTTP(w, req)
		if w.Code != 403 {
			t.Errorf("%s: got %d", p, w.Code)
		}
	}
}
