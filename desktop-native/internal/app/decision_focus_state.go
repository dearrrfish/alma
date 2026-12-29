//go:build !js

package app

// One presentation on the MyGo thread. A blur permanently relinquishes the
// original target, even if the panel regains focus before the queue drains.
type decisionFocus struct {
	offBlur, offClosed func()
	restore, dispose   func()
	ownsFocus          func() bool
	interacted         bool
}

func (f *decisionFocus) clear() {
	old := *f
	*f = decisionFocus{}
	if old.offBlur != nil {
		old.offBlur()
	}
	if old.offClosed != nil {
		old.offClosed()
	}
	if old.dispose != nil {
		old.dispose()
	}
}

// A pending queue is hidden by explicit dismissal or blur. A drained queue
// can also mean expiry, remote completion or background cleanup.
func (f *decisionFocus) release(pending, focused, allowed bool, hidden func() bool) func() {
	defer f.clear()
	if f.restore == nil || !focused || !allowed || (!pending && !f.interacted) {
		return nil
	}
	if f.ownsFocus != nil && !f.ownsFocus() {
		return nil
	}
	restore, dispose := f.restore, f.dispose
	f.dispose = nil
	return func() {
		if restore == nil {
			return
		}
		fn := restore
		restore = nil
		if dispose != nil {
			defer dispose()
		}
		if hidden() {
			fn()
		}
	}
}
