//go:build !js

package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) decisionView(c *ui.Context) {
	p := canvasPalette(a.palette(c))
	dc := a.decisions
	root := ui.Column(c.Key("decision")).Fill().Background(p.Background).Border(1, p.Border).Radius(radiusXl).Clip()
	s := ui.Local(root, "keys", func() decisionViewState { return decisionViewState{} })
	if c.WindowFocused() && !root.FocusWithin() && c.Shortcut(0, ui.KeyEscape) {
		a.decisionHide()
		return
	}
	var item *api.DecisionItem
	var approval *api.ApprovalRequest
	if dc != nil {
		item, approval = dc.active(), dc.activeApproval()
	}
	if item == nil && approval == nil {
		*s = decisionViewState{}
		root.Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, i18n.T("decision.empty", "No pending decisions")).TextColor(p.MutedForeground)
		})
		return
	}
	if dc.pendingTotal() < 2 {
		dc.overview = false
	}
	s.bind(dc.draft())
	// A previously expanded, unavailable hint may become resolvable later.
	// Navigate only on the shortcut's own frame.
	wasShowingSource := s.source
	if !c.WindowFocused() {
		s.pending, s.fromEditor = ui.InputEvent{}, false
		s.focus = true
	} else {
		s.applyKeys(dc, item, a.decisionHide)
	}
	item, approval = dc.active(), dc.activeApproval()
	if item == nil && approval == nil {
		return
	}
	d := dc.draft()
	s.bind(d)
	if s.source && !wasShowingSource && item != nil && dc.root.decisionOpenSource(item.RequestID) {
		s.source = false
		return
	}
	c.After(time.Second)
	width, height := c.Size()
	compact := width < 680 && dc.overview
	if !root.FocusWithin() && c.WindowFocused() {
		s.focus = true
	}
	// Key the complete subtree, including the input's IME and undo history,
	// by draft identity. A new service instance can reuse a request ID; a
	// tool approval has no draft and keys on its own request ID.
	var key any = dc.current
	if d != nil {
		key = d
	}
	shown := dc.current
	root.Children(func() {
		ui.Column(c.Key(key)).Fill().Children(func() {
			decisionHeader(c, p, dc, item, approval, s, a.decisionHide)
			// Constrain both scroll panes to the space below the fixed header.
			// Omit the covered editor entirely, including its Tab stops.
			ui.Row(c).Grow(1).MinHeight(0).AlignItems(ui.Stretch).Clip().Children(func() {
				if dc.overview {
					decisionOverview(c, p, dc, s, compact)
				}
				if !compact {
					if approval != nil {
						dc.root.decisionApprovalView(c, p, approval, s)
					} else {
						decisionCard(c, p, dc, item, s, height)
					}
				}
			})
		})
	})
	s.pasted = false
	if dc.current != shown || width < 680 && dc.overview != compact {
		c.AnimationFrame()
	}
}

func decisionExpired(item *api.DecisionItem) bool {
	return !item.ExpiresAt.IsZero() && !time.Now().Before(item.ExpiresAt)
}

func decisionCountdown(c *ui.Context, p *theme.Palette, expires time.Time) {
	if expires.IsZero() {
		return
	}
	left := max(expires.Sub(time.Now().UTC()), 0)
	seconds := int((left + time.Second - 1) / time.Second)
	color := p.MutedForeground
	if left < time.Minute {
		color = p.Destructive
	}
	ui.Text(c, fmt.Sprintf("%d:%02d", seconds/60, seconds%60)).FontSize(textSm).TextColor(color).Shrink(0)
}

func decisionButton(c *ui.Context, p *theme.Palette, s *decisionViewState, label string, primary, disabled bool) bool {
	b := qwShareButton(c, p, primary, true, nil, label, disabled).HandleInput(s.keys(decisionAction))
	if b.Focused() {
		b.Border(1, p.Ring)
	}
	return b.Clicked() && !disabled && !s.composing
}

// decisionHeader is the panel's fixed top row: the position in the mixed
// queue, where the selected request comes from, and Hide. A tool approval has
// no timeout, so it carries no countdown.
func decisionHeader(c *ui.Context, p *theme.Palette, dc *decisionController, item *api.DecisionItem, r *api.ApprovalRequest, s *decisionViewState, hide func()) {
	ui.Row(c).AlignItems(ui.Center).Gap(5).Padding(8, 10).Shrink(0).Children(func() {
		if n := dc.pendingTotal(); n > 1 {
			pos := 0
			for i, pending := range dc.pendingIDs() {
				if pending == dc.current {
					pos = i + 1
					break
				}
			}
			if decisionButton(c.Key("prev"), p, s, "‹", false, false) {
				dc.move(-1)
			}
			count := fmt.Sprintf("%d / %d %s", pos, n, i18n.T("decision.pending", "pending"))
			if decisionButton(c.Key("count"), p, s, count, dc.overview, false) {
				dc.overview = !dc.overview
				s.focus = true
			}
			if decisionButton(c.Key("next"), p, s, "›", false, false) {
				dc.move(1)
			}
		}
		var source string
		if r != nil {
			source = dc.root.decisionApprovalSource(r)
		} else {
			source = strings.Trim(strings.Join([]string{item.SourceAgent, item.SessionID}, " · "), " ·")
		}
		if source == "" {
			source = i18n.T("decision.unknown", "Unknown source")
		}
		ui.Text(c, source).FontSize(textSm).TextColor(p.MutedForeground).Grow(1).MinWidth(0).MaxLines(1).Tooltip(source).DragWindow()
		if item != nil {
			decisionCountdown(c, p, item.ExpiresAt)
		}
		if decisionButton(c.Key("hide"), p, s, i18n.T("decision.hide", "Hide"), false, false) {
			hide()
		}
	})
}

func decisionOverview(c *ui.Context, p *theme.Palette, dc *decisionController, s *decisionViewState, compact bool) {
	list := ui.Scroll(c.Key("overview")).Background(p.Muted).Padding(7).Gap(4)
	if compact {
		list.Grow(1).MinWidth(0)
	} else {
		list.Width(214).Shrink(0)
	}
	list.Children(func() {
		for _, id := range dc.pendingIDs() {
			title, source := "", ""
			var expires time.Time
			if it := dc.itemFor(id); it != nil {
				title, source, expires = it.Title, it.SourceAgent, it.ExpiresAt
			} else if r := dc.approvalFor(id); r != nil {
				title, source = msgApprovalOverviewLabel(r), dc.root.decisionApprovalSource(r)
			} else {
				continue
			}
			row := ui.ButtonBase(c.Key(id)).Label(title).Padding(8).Radius(radiusSm).HandleInput(s.keys(decisionAction))
			if id == dc.current || row.Hovered() {
				row.Background(p.Card)
			}
			if row.Focused() || id == dc.current && s.focus {
				row.Border(1, p.Ring)
				if compact && s.focus {
					row.Focus()
					s.focus = false
				}
			}
			row.Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
					ui.Text(c, title).FontSize(textSm).FontWeight(600).MaxLines(1).TextColor(p.Foreground)
					ui.Row(c).Gap(5).Children(func() {
						ui.Text(c, source).Grow(1).MinWidth(0).MaxLines(1).TextColor(p.MutedForeground).FontSize(textSm)
						decisionCountdown(c, p, expires)
					})
				})
			})
			if row.Clicked() && !s.composing {
				dc.selectID(id)
				dc.overview = !compact
				s.focus = true
				c.AnimationFrame()
			}
		}
	})
}

func decisionCard(c *ui.Context, p *theme.Palette, dc *decisionController, item *api.DecisionItem, s *decisionViewState, height float32) {
	d := s.owner
	locked := d.submitting || dc.current != item.RequestID || decisionExpired(item)
	ui.Column(c.Key("card")).Grow(1).MinWidth(0).Gap(7).Padding(0, 12, 10, 12).Children(func() {
		ui.Scroll(c.Key("body")).Grow(1).MinHeight(0).Gap(7).Children(func() {
			if dc.root.decisionSourceAvailable(*item) {
				if decisionButton(c.Key("source"), p, s, i18n.T("decision.viewSession", "View session"), false, locked) {
					dc.root.decisionOpenSource(item.RequestID)
				}
			} else {
				ui.Text(c, i18n.T("decision.sourceUnavailable", "Source session unavailable")).TextColor(p.MutedForeground).FontSize(textSm)
				if s.source {
					ui.Text(c, i18n.T("decision.source", "Reported source")+" · "+item.SourceAgent+"\n"+item.SessionID).
						TextColor(p.MutedForeground).FontSize(textSm)
				}
			}
			ui.Text(c, item.Title).FontWeight(600).FontSize(16).TextColor(p.Foreground)
			ui.Text(c, item.Question).FontSize(textBody).TextColor(p.Foreground)
			if item.Context != "" {
				label := i18n.T("decision.showContext", "Show context")
				if d.expanded {
					label = i18n.T("decision.hideContext", "Hide context")
				}
				if decisionButton(c.Key("context"), p, s, label, false, locked) {
					d.expanded = !d.expanded
				}
				if d.expanded {
					ui.Scroll(c.Key("context-body")).MaxHeight(min(height/3, 160)).Background(p.Muted).Padding(8).Radius(radiusSm).Children(func() {
						ui.Text(c, item.Context).FontSize(textSm).TextColor(p.Foreground)
					})
				}
			}
			if len(item.Options) > 0 {
				decisionOptions(c, p, item, s, locked)
			}
		})
		if item.AllowFreeText {
			label := i18n.T("decision.reply", "Your answer")
			in := ui.TextInput(c.Key("reply"), &s.input).Label(label).Placeholder(label).Height(32).Shrink(0).Disabled(locked).
				HandleInput(s.keys(decisionEditor)).OnTextKey(s.textKey).OnPaste(func(string) bool {
				s.pasted = true
				return false
			})
			if s.focus && len(item.Options) == 0 && !locked {
				in.Focus()
				s.focus = false
			}
			s.composing = in.Composing()
			if !locked && !s.composing {
				d.text = decisionSingleLine(s.input)
				s.input = d.text
			}
		}
		if !dc.online || d.problem != "" {
			problem := d.problem
			if !dc.online {
				problem = i18n.T("decision.offline", "Offline · Draft saved in memory")
			}
			ui.Text(c, problem).FontSize(textSm).TextColor(p.Destructive).MaxLines(2).Tooltip(problem)
		}
		ui.Row(c).Gap(6).AlignItems(ui.Center).Shrink(0).Children(func() {
			blocked := locked || !dc.online || s.composing || s.pasted
			if decisionButton(c.Key("cancel"), p, s, i18n.T("decision.cancel", "Cancel request"), false, blocked) {
				dc.submit(true)
			}
			ui.Box(c).Grow(1)
			label := i18n.T("decision.submit", "Submit")
			if d.submitting {
				label = i18n.T("decision.submitting", "Submitting…")
			}
			if decisionButton(c.Key("submit"), p, s, label, true, blocked || !dc.valid()) {
				dc.submit(false)
			}
		})
	})
}

func decisionOptions(c *ui.Context, p *theme.Palette, item *api.DecisionItem, s *decisionViewState, locked bool) {
	d := s.owner
	group := ui.Column(c.Key("choices")).Gap(4).Focusable().Label(i18n.T("decision.options", "Options")).HandleInput(s.keys(decisionChoices))
	if s.focus && !locked {
		group.Focus()
		s.focus = false
	}
	group.Children(func() {
		for i, opt := range item.Options {
			row := ui.Row(c.Key(opt.ID)).Padding(8).Gap(8).Radius(radiusSm).Border(1, p.Border).Disabled(locked)
			if row.Clicked() {
				group.Focus()
				decisionChoose(item, d, i)
			}
			if group.Focused() && i == d.cursor {
				row.Border(1, p.Ring)
				if s.reveal {
					row.ScrollIntoView()
					s.reveal = false
				}
			}
			if d.selected[opt.ID] || row.Hovered() {
				row.Background(p.Accent)
			}
			row.Children(func() {
				mark := "○"
				if item.MultiSelect {
					mark = "□"
				}
				if d.selected[opt.ID] {
					mark = "✓"
				}
				if i < 9 {
					mark = fmt.Sprintf("%d  %s", i+1, mark)
				}
				ui.Text(c, mark).FontSize(textBody).TextColor(p.Foreground).Shrink(0)
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, opt.Label).FontSize(textBody).FontWeight(500).TextColor(p.Foreground)
					if opt.Description != "" {
						ui.Text(c, opt.Description).FontSize(textSm).TextColor(p.MutedForeground)
					}
				})
			})
		}
	})
}
