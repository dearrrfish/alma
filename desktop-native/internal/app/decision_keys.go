//go:build !js

package app

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
)

// Retained by the Quick Chat surface. The editor buffer is deliberately
// separate from the shared draft: MyGo can flush edits between builds.
type decisionViewState struct {
	owner             *decisionDraft
	input             string
	source            bool
	focus, reveal     bool
	composing, pasted bool
	pending           ui.InputEvent
	fromEditor        bool
}

func (s *decisionViewState) bind(d *decisionDraft) {
	if s.owner != d {
		text := ""
		if d != nil {
			text = d.text
		}
		*s = decisionViewState{owner: d, input: text, focus: true, reveal: true}
	}
}

func decisionChoose(item *api.DecisionItem, d *decisionDraft, index int) {
	if d.submitting || index < 0 || index >= len(item.Options) {
		return
	}
	d.cursor = index
	id := item.Options[index].ID
	if !item.MultiSelect {
		d.selected = map[string]bool{id: true}
	} else if d.selected[id] {
		delete(d.selected, id)
	} else {
		if d.selected == nil {
			d.selected = make(map[string]bool)
		}
		d.selected[id] = true
	}
}

type decisionControl int

const (
	decisionAction decisionControl = iota
	decisionChoices
	decisionEditor
)

// HandleInput runs before built-in button activation and, unlike Shortcut,
// reports OS auto-repeat. Leave Tab and modified editor keys to MyGo.
func (s *decisionViewState) keys(control decisionControl) func(ui.InputEvent) bool {
	return func(ev ui.InputEvent) bool {
		if ev.Kind != ui.InputKeyDown {
			return false
		}
		if control == decisionEditor {
			// OnTextKey sees the live IME state after pending edits drain.
			return ev.Repeat && (ev.Key == ui.KeyEnter || ev.Key == ui.KeyEscape)
		}
		if ev.Mods == 0 && control == decisionAction && (ev.Key == ui.KeyEnter || ev.Key == ui.KeySpace) {
			// Let MyGo activate the focused button once.
			return ev.Repeat || s.pending.Kind != 0
		}
		queue := ev.Mods == ui.Cmd && (ev.Key == ui.KeyLeft || ev.Key == ui.KeyRight || ev.Key == ui.KeyL || ev.Key == ui.KeyO)
		choice := control == decisionChoices && (ev.Key == ui.KeyEnter || ev.Key == ui.KeyUp || ev.Key == ui.KeyDown ||
			ev.Key == ui.KeySpace || ev.Key >= ui.Key1 && ev.Key <= ui.Key9)
		if !queue && (ev.Mods != 0 || ev.Key != ui.KeyEscape && !choice) {
			return false
		}
		if !ev.Repeat && s.pending.Kind == 0 {
			s.pending = ev
		}
		return true
	}
}

func (s *decisionViewState) textKey(k ui.TextKey) bool {
	if k.Key != ui.KeyEnter && k.Key != ui.KeyEscape {
		return false
	}
	if k.Composing() || s.pasted || k.Mods != 0 || s.pending.Kind != 0 {
		return true
	}
	// Enter can follow typing in the same frame. Capture the editor's live
	// value so the controller never sends the previous frame's answer.
	s.pending = ui.InputEvent{Kind: ui.InputKeyDown, Key: k.Key, Text: k.Text()}
	s.fromEditor = true
	return true
}

// A single-line MyGo editor already replaces CR/LF with spaces, preserving
// selection and undo. Also fold Unicode line separators from native inserts.
func decisionSingleLine(text string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\u0085', '\u2028', '\u2029':
			return ' '
		}
		return r
	}, text)
}

// applyKeys answers the panel's own keys. A selected tool approval has no
// item and no draft: it can be hidden and left for another request, but no
// key answers it — only the card's own buttons do.
func (s *decisionViewState) applyKeys(dc *decisionController, item *api.DecisionItem, hide func()) {
	ev, fromEditor := s.pending, s.fromEditor
	s.pending, s.fromEditor = ui.InputEvent{}, false
	if ev.Kind != ui.InputKeyDown || ev.Repeat || s.composing {
		return
	}
	// Even a locked request can be hidden or left for another one.
	d := s.owner
	if item != nil && d != nil && (d.submitting || decisionExpired(item)) && ev.Mods == 0 && ev.Key != ui.KeyEscape {
		return
	}
	switch ev.Key {
	case ui.KeyEscape:
		hide()
	case ui.KeyLeft, ui.KeyRight:
		if dc.pendingTotal() > 1 {
			delta := 1
			if ev.Key == ui.KeyLeft {
				delta = -1
			}
			dc.move(delta)
		}
	case ui.KeyL:
		dc.overview = dc.pendingTotal() > 1 && !dc.overview
		s.focus = true
	case ui.KeyO:
		s.source = !s.source
	case ui.KeyUp, ui.KeyDown:
		if item == nil || d == nil {
			return
		}
		if n := len(item.Options); n > 0 {
			if ev.Key == ui.KeyUp {
				d.cursor = (d.cursor + n - 1) % n
			} else {
				d.cursor = (d.cursor + 1) % n
			}
			s.reveal = true
		}
	case ui.KeySpace:
		if item != nil && d != nil {
			decisionChoose(item, d, d.cursor)
		}
	case ui.KeyEnter:
		if item == nil || d == nil {
			return
		}
		if fromEditor && !s.pasted && item.AllowFreeText {
			d.text = decisionSingleLine(ev.Text)
		}
		if !s.pasted && dc.valid() {
			dc.submit(false)
		}
	default:
		if item != nil && d != nil && ev.Key >= ui.Key1 && ev.Key <= ui.Key9 {
			decisionChoose(item, d, int(ev.Key-ui.Key1))
			s.reveal = true
		}
	}
}
