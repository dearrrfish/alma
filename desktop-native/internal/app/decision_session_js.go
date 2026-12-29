package app

import (
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// The browser never attaches to the desktop decision service.
func (*App) decisionReminder(*ui.Context, *theme.Palette)      {}
func (*App) decisionBadge(*ui.Context, *theme.Palette, string) {}
