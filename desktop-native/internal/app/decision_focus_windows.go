package app

import "github.com/egoist/mygo"

// ShowWindow(SW_HIDE) normally selects a successor itself. Never undo that
// selection, attach input queues, or retry a denied foreground request.
func (f *decisionFocus) captureNative(panel, target *mygo.Window) {
	h := slwCall(slwGetForegroundWindow)
	if h == 0 || h == panel.NativeHandle() || target != nil && target.NativeHandle() != h {
		return
	}
	pid := slwWindowPID(h)
	if pid == 0 {
		return
	}
	f.restore = func() {
		if slwWindowPID(h) != pid || slwCall(slwIsWindowVisible, h) == 0 || slwCall(slwIsIconic, h) != 0 || slwCloaked(h) {
			return
		}
		if target != nil && (!decisionTargetLive(target) || target.NativeHandle() != h) {
			return
		}
		if slwCall(slwGetForegroundWindow) == 0 {
			slwCall(slwSetForegroundWindow, h)
		}
	}
}
