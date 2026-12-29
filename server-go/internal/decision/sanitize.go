package decision

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// sanitizeText strips what can break the layout of a card or disguise a
// command: ANSI escape sequences, non-printing control and format characters,
// and the Unicode bidirectional overrides that make text read backwards or
// hide its tail. Tabs and newlines survive, because a context may be code or
// a command, and so do ZWJ and ZWNJ, so emoji and joined scripts keep their
// shape. A byte that is not valid UTF-8 becomes U+FFFD instead of vanishing,
// so two words cannot be joined into one.
//
// It is idempotent: sanitizing sanitized text changes nothing, so the parser
// and the queue can both apply it.
func sanitizeText(s string) string {
	if s == "" || isCleanText(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteRune(utf8.RuneError)
			i++
		case r == 0x1b: // ESC: drop the whole sequence, not just the byte
			i = skipEscape(s, i+size)
		case r == 0x9b: // C1 CSI
			i = skipCSI(s, i+size)
		case r == 0x9d: // C1 OSC
			i = skipOSC(s, i+size)
		default:
			if keepRune(r) {
				b.WriteRune(r)
			}
			i += size
		}
	}
	return b.String()
}

// isCleanText reports whether sanitizeText would return s unchanged. It lets
// the common case skip the copy.
func isCleanText(s string) bool {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError || !keepRune(r) {
			return false
		}
		i += size
	}
	return true
}

// keepRune reports whether r survives sanitizing.
func keepRune(r rune) bool {
	if r == '\n' || r == '\t' {
		return true
	}
	if r == '\u200c' || r == '\u200d' {
		// ZWNJ and ZWJ join emoji sequences and several scripts; they are
		// invisible but not a way to reorder text.
		return true
	}
	if r == '\u2028' || r == '\u2029' {
		// Line and paragraph separators break a single line the way a
		// newline would not.
		return false
	}
	if isBidiControl(r) {
		return false
	}
	if unicode.IsControl(r) { // Cc: C0, DEL and C1
		return false
	}
	return !unicode.Is(unicode.Cf, r)
}

// isBidiControl reports whether r is one of the Unicode bidirectional
// controls, the ones that reverse the reading order of what follows them —
// RLO and LRO among them — or isolate a run of text.
func isBidiControl(r rune) bool {
	switch r {
	case 0x061c, // ARABIC LETTER MARK
		0x200e, // LEFT-TO-RIGHT MARK
		0x200f, // RIGHT-TO-LEFT MARK
		0x202a, // LEFT-TO-RIGHT EMBEDDING
		0x202b, // RIGHT-TO-LEFT EMBEDDING
		0x202c, // POP DIRECTIONAL FORMATTING
		0x202d, // LEFT-TO-RIGHT OVERRIDE
		0x202e, // RIGHT-TO-LEFT OVERRIDE
		0x2066, // LEFT-TO-RIGHT ISOLATE
		0x2067, // RIGHT-TO-LEFT ISOLATE
		0x2068, // FIRST STRONG ISOLATE
		0x2069: // POP DIRECTIONAL ISOLATE
		return true
	}
	return false
}

// skipEscape returns the index just past the escape sequence whose introducer
// (ESC) ended at i. A sequence that never terminates swallows the rest of the
// string, which is what a terminal would do with it.
func skipEscape(s string, i int) int {
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[':
		return skipCSI(s, i+1)
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM, APC: string sequences
		return skipString(s, i+1)
	}
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7e {
		i++
	}
	return i
}

// skipCSI returns the index just past a control sequence: parameter bytes,
// then intermediate bytes, then one final byte.
func skipCSI(s string, i int) int {
	for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
		i++
	}
	for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
		i++
	}
	return i
}

// skipOSC returns the index just past an OSC sequence, which BEL or ST ends.
func skipOSC(s string, i int) int {
	for i < len(s) {
		if s[i] == 0x07 {
			return i + 1
		}
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
			return i + 2
		}
		i++
	}
	return i
}

// skipString is skipOSC for the other string sequences: ST ends them.
func skipString(s string, i int) int {
	for i < len(s) {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
			return i + 2
		}
		if s[i] == 0x07 {
			return i + 1
		}
		i++
	}
	return i
}
