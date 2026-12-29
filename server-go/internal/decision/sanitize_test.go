package decision

import (
	"context"
	"errors"
	"testing"
)

// Escape sequences, control characters and the bidirectional overrides are
// stripped; tabs, newlines and the joiners that emoji and joined scripts need
// survive.
func TestSanitizeText(t *testing.T) {
	for _, c := range []struct {
		name, in, want string
	}{
		{"plain text", "Deploy?", "Deploy?"},
		{"empty", "", ""},
		{"csi colour", "\x1b[31mred\x1b[0m", "red"},
		{"csi clear screen", "a\x1b[2Jb", "ab"},
		{"csi with intermediates", "a\x1b[1;2 qb", "ab"},
		{"osc title", "\x1b]0;pwned\x07visible", "visible"},
		{"osc terminated by st", "\x1b]0;pwned\x1b\\visible", "visible"},
		{"c1 csi", "\u009b31mred", "red"},
		{"other escape", "\x1b(Btext", "text"},
		{"unterminated csi", "a\x1b[", "a"},
		{"rlo", "safe\u202egnp.exe", "safegnp.exe"},
		{"lro", "a\u202db", "ab"},
		{"bidi isolates", "a\u2066b\u2069c", "abc"},
		{"bidi marks", "a\u200eb\u200fc\u061cd", "abcd"},
		{"c0 controls", "a\x00b\x07c\x7fd", "abcd"},
		{"c1 controls", "a\u0085b\u009fc", "abc"},
		{"crlf becomes a newline", "one\r\ntwo", "one\ntwo"},
		{"lone cr", "one\rtwo", "onetwo"},
		{"tab and newline survive", "a\tb\nc", "a\tb\nc"},
		{"zwj survives", "👩\u200d💻", "👩\u200d💻"},
		{"zwnj survives", "a\u200cb", "a\u200cb"},
		{"zero width space", "a\u200bb", "ab"},
		{"byte order mark", "\ufefftitle", "title"},
		{"line separator", "a\u2028b", "ab"},
		{"paragraph separator", "a\u2029b", "ab"},
		{"invalid utf8", "a\xffb", "a\ufffdb"},
		{"emoji and cjk", "🚀 部署", "🚀 部署"},
	} {
		if got := sanitizeText(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		// Sanitizing twice changes nothing: the parser and the queue both
		// apply it.
		if got := sanitizeText(sanitizeText(c.in)); got != c.want {
			t.Errorf("%s: not idempotent: %q, want %q", c.name, got, c.want)
		}
	}
}

// Every text field of a request is clean by the time the desktop reads it.
func TestParseRequestSanitizesText(t *testing.T) {
	req, err := ParseRequest([]byte(`{
		"title":"\u001b[31mDeploy\u001b[0m\u202e?",
		"question":"run\u0007 it",
		"context":"line one\r\nline two\tindented\u202e",
		"options":[{"id":"a","label":"\u001b[1mApply\u001b[0m","description":"desc\u200bription"}],
		"default_option_id":"a"
	}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if req.Title != "Deploy?" {
		t.Fatalf("title %q", req.Title)
	}
	if req.Question != "run it" {
		t.Fatalf("question %q", req.Question)
	}
	if req.Context != "line one\nline two\tindented" {
		t.Fatalf("context %q", req.Context)
	}
	if req.Options[0].Label != "Apply" || req.Options[0].Description != "description" {
		t.Fatalf("option %+v", req.Options[0])
	}
}

// A title or a label that is nothing but escape sequences is empty once
// cleaned, so it is refused like any other blank one.
func TestParseRequestRefusesTextThatIsOnlyEscapes(t *testing.T) {
	for _, body := range []string{
		`{"title":"\u001b[31m\u001b[0m\u202e","question":"q"}`,
		`{"title":"t","question":"\u001b[2J\u200b"}`,
		`{"title":"t","question":"q","options":[{"id":"a","label":"\u001b[1m"}]}`,
	} {
		if _, err := ParseRequest([]byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", body, err)
		}
	}
}

// A Request built by hand is cleaned at enqueue, so a caller that skips
// ParseRequest cannot put escape sequences in front of the person either. The
// reply is cleaned the same way.
func TestQueueSanitizesAHandBuiltRequest(t *testing.T) {
	q := New(Config{})
	defer q.Close()

	req := testRequest("\x1b[31mDeploy\x1b[0m")
	req.Question = "Which\u202e?"
	req.Context = "\x1b]0;title\x07rm -rf /"
	req.Options = []Option{{ID: "preview", Label: "Preview\x1b[2J", Description: "see\u200b it"}}
	done := startAsk(q, context.Background(), "a", req)
	item := waitPending(t, q, 1).Pending[0]

	if item.Title != "Deploy" || item.Question != "Which?" || item.Context != "rm -rf /" {
		t.Fatalf("item %+v", item.Request)
	}
	if item.Options[0].Label != "Preview" || item.Options[0].Description != "see it" {
		t.Fatalf("option %+v", item.Options[0])
	}

	if err := q.Answer(item.RequestID, Answer{FreeText: "\x1b[31m预览\x1b[0m\u202e"}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	got := waitResult(t, done)
	if got.res.FreeText != "预览" {
		t.Fatalf("free text %q", got.res.FreeText)
	}

	blank := testRequest("\x1b[31m\x1b[0m\u202e")
	if _, err := q.Ask(context.Background(), blank); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a title of nothing but escapes: %v, want ErrInvalid", err)
	}
	// Free text of nothing but controls is no text at all.
	again := startAsk(q, context.Background(), "b", testRequest("Pick"))
	id := pendingID(t, q)
	if err := q.Answer(id, Answer{FreeText: "\x1b[31m\u200b \u202e"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a reply of nothing but controls: %v, want ErrInvalid", err)
	}
	if err := q.Cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	waitResult(t, again)
}
