//go:build js

package app

import "github.com/egoist/mygo"

func (*App) decisionTrayLabel() string                                 { return "" }
func (*App) decisionTrayKey() string                                   { return "" }
func (*App) decisionTrayTip(tip string) string                         { return tip }
func (*App) decisionTrayItems(items []*mygo.MenuItem) []*mygo.MenuItem { return items }
func (*App) decisionTrayOpen()                                         {}
