//go:build !js

package app

import (
	"strings"
	"testing"
	"time"
)

func TestDecisionTrayPending(t *testing.T) {
	c := newTestDecisionQueue(t)
	a := c.root
	before := a.menusTrayItems("rec", "toggle")
	c.apply(decisionSnapshot(1, "a", "b", "expired"))
	c.items[2].ExpiresAt = time.Now().Add(-time.Second)
	if !strings.HasSuffix(c.trayLabel(true), " (2)") || c.trayLabel(false) == "" || strings.Contains(c.trayLabel(false), "2") {
		t.Fatal("count must exclude expired items and respect badge visibility")
	}
	pending := a.menusTrayItems("rec", "toggle")
	if len(pending) != len(before)+1 || pending[2].Click == nil || pending[2].Label != a.decisionTrayLabel() {
		t.Fatal("missing manual decision entry next to Quick Chat")
	}
	c.items = c.items[2:]
	if a.decisionTrayLabel() != "" || len(a.menusTrayItems("rec", "toggle")) != len(before) {
		t.Fatal("stale count or menu entry after expiry")
	}
}
