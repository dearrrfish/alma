package app

import "github.com/egoist/mygo/ui"

// The browser has no native decision panel or global shortcut.
func (*App) decisionManual() bool     { return false }
func (*App) decisionHide()            {}
func (*App) decisionView(*ui.Context) {}
