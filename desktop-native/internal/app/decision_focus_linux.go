package app

import (
	"os"
	"strings"
	"sync"

	"github.com/egoist/mygo"
)

// Use GTK's existing display and its managed GdkWindow references. A raw
// XID can be reused while the question is open. Never open an XWayland
// connection or set X input focus behind the window manager's back.
type decisionGDK struct {
	screen    func() uintptr
	active    func(uintptr) uintptr
	window    func(uintptr) uintptr
	visible   func(uintptr) int32
	destroyed func(uintptr) int32
	focus     func(uintptr, uint32)
	unref     func(uintptr)
}

var decisionLoadGDK = sync.OnceValue(func() *decisionGDK {
	lib, err := slxOpen("libgtk-3.so.0")
	if err != nil {
		return nil
	}
	var g decisionGDK
	if !slxBind(lib, &g.screen, "gdk_screen_get_default") ||
		!slxBind(lib, &g.active, "gdk_screen_get_active_window") ||
		!slxBind(lib, &g.window, "gtk_widget_get_window") ||
		!slxBind(lib, &g.visible, "gdk_window_is_visible") ||
		!slxBind(lib, &g.destroyed, "gdk_window_is_destroyed") ||
		!slxBind(lib, &g.focus, "gdk_window_focus") ||
		!slxBind(lib, &g.unref, "g_object_unref") {
		return nil
	}
	return &g
})

func (f *decisionFocus) captureNative(panel, target *mygo.Window) {
	if !slx11Session() || strings.EqualFold(os.Getenv("XDG_SESSION_TYPE"), "wayland") {
		return
	}
	g := decisionLoadGDK()
	if g == nil || g.screen() == 0 {
		return
	}
	h := g.active(g.screen()) // transfer full
	if h == 0 {
		return
	}
	if h == g.window(panel.NativeHandle()) || target != nil && h != g.window(target.NativeHandle()) {
		g.unref(h)
		return
	}
	f.dispose = func() { g.unref(h) }
	// GTK's IsFocused may still reflect the previous event. Check the WM
	// directly both before Hide and before requesting activation.
	panelActive := func(allowVacant bool) bool {
		active := g.active(g.screen())
		if active == 0 {
			return allowVacant
		}
		defer g.unref(active)
		return active == g.window(panel.NativeHandle())
	}
	f.ownsFocus = func() bool { return panelActive(false) }
	f.restore = func() {
		if g.destroyed(h) != 0 || g.visible(h) == 0 || target != nil && !decisionTargetLive(target) {
			return
		}
		if panelActive(true) {
			g.focus(h, 0) // GDK_CURRENT_TIME, subject to WM activation policy
		}
	}
}
