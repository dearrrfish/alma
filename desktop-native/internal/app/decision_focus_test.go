//go:build !js

package app

import "testing"

func TestDecisionFocusRelease(t *testing.T) {
	for _, tc := range []struct {
		name                                                string
		pending, interacted, focused, allowed, hidden, want bool
	}{
		{"explicit dismissal", true, false, true, true, true, true},
		{"local submit", false, true, true, true, true, true},
		{"remote completion", false, false, true, true, true, false},
		{"blur during submit", false, true, false, true, true, false},
		{"blur with pending", true, false, false, true, true, false},
		{"disabled or quitting", true, true, true, false, true, false},
		{"panel reopened or replaced", true, true, true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var restored, disposed, unsubscribed int
			f := decisionFocus{
				interacted: tc.interacted,
				restore:    func() { restored++ },
				dispose:    func() { disposed++ },
				offBlur:    func() { unsubscribed++ },
				offClosed:  func() { unsubscribed++ },
			}
			after := f.release(tc.pending, tc.focused, tc.allowed, func() bool { return tc.hidden })
			if restored != 0 || unsubscribed != 2 || f.interacted || f.restore != nil {
				t.Fatal("must relinquish the session before Hide without activating a window")
			}
			if after != nil {
				after()
				after()
			}
			if (restored == 1) != tc.want || restored > 1 || disposed != 1 {
				t.Fatalf("restored %d, disposed %d", restored, disposed)
			}
		})
	}
}

func TestDecisionFocusNativeSwitchBeforeBlur(t *testing.T) {
	var disposed bool
	f := decisionFocus{
		interacted: true,
		ownsFocus:  func() bool { return false },
		restore:    func() { t.Fatal("activated after a native focus change") },
		dispose:    func() { disposed = true },
	}
	if f.release(true, true, true, func() bool { return true }) != nil || !disposed {
		t.Fatal("stale GTK focus must yield to the current foreground window")
	}
}

func TestDecisionFocusBlurThenRefocus(t *testing.T) {
	f := decisionFocus{interacted: true, restore: func() { t.Fatal("restored stale target") }}
	blur := f.clear
	blur()
	if f.release(true, true, true, func() bool { return true }) != nil {
		t.Fatal("refocusing the panel revived the old target")
	}
}
