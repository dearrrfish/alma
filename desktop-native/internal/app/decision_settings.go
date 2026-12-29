package app

import (
	"runtime"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type decisionPreferences struct {
	popupPolicy                            string
	notifications, showBadge, restoreFocus bool
}

// Keep presentation preferences on this desktop. They never grant either role.
func readDecisionPreferences(get func(string, any) bool) decisionPreferences {
	p := decisionPreferences{notifications: true, showBadge: true, restoreFocus: true}
	get("decisions.popupPolicy", &p.popupPolicy)
	switch p.popupPolicy {
	case "manual", "always":
	default:
		p.popupPolicy = "when-background"
	}
	get("decisions.notifications", &p.notifications)
	get("decisions.showBadge", &p.showBadge)
	get("decisions.restoreFocus", &p.restoreFocus)
	return p
}
func (*App) decisionPrefs() decisionPreferences { return readDecisionPreferences(artPrefGet) }

func (a *App) decisionSettings(c *ui.Context, p *theme.Palette, group string) {
	if (runtime.GOOS != "linux" && runtime.GOOS != "darwin") || a.rcRemote() {
		return
	}
	prefs := a.decisionPrefs()
	T := i18n.T
	opts := []selOpt{{"when-background", T("decision.background", "When Alma is in the background")}, {"always", T("decision.always", "Always, unless editing")}, {"manual", T("decision.manual", "Open manually")}}
	sRowOf(c.Key("decisions.popupPolicy"), p, sRowSpec{title: T("decision.popupPolicy", "Show decision panel"), desc: group, control: func() {
		if v, ok := a.sw.rowSelect(c, p, "decisions.popupPolicy", prefs.popupPolicy, opts); ok {
			artPrefSet("decisions.popupPolicy", v)
			a.invalidateAll()
		}
	}})
	for _, row := range []struct {
		key, label string
		on         bool
	}{
		{"notifications", T("decision.notifications", "Notify me about pending decisions"), prefs.notifications},
		{"showBadge", T("decision.showBadge", "Show pending decision counts"), prefs.showBadge},
		{"restoreFocus", T("decision.restoreFocus", "Return focus after answering"), prefs.restoreFocus},
	} {
		key := "decisions." + row.key
		sRow(c.Key(key), p, row.label, group, func() {
			if sSwitch(c, p, row.label, row.on) {
				artPrefSet(key, !row.on)
				root := a.nwRoot()
				root.menusTrayMenu()
				root.invalidateAll()
				for child := range root.nw.kids {
					child.invalidateAll()
				}
			}
		})
	}
}
