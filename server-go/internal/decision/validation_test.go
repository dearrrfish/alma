package decision

import (
	"errors"
	"strings"
	"testing"
)

func TestParseRequestAppliesDefaults(t *testing.T) {
	req, err := ParseRequest([]byte(`{"title":"  Deploy?  ","question":" Deploy to production? "}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if req.Title != "Deploy?" || req.Question != "Deploy to production?" {
		t.Fatalf("title and question must be trimmed: %+v", req)
	}
	if req.TimeoutSec != DefaultTimeoutSec {
		t.Fatalf("timeout %d, want %d", req.TimeoutSec, DefaultTimeoutSec)
	}
	if !req.AllowFreeText {
		t.Fatal("allow_free_text must default to true")
	}
	if req.MultiSelect {
		t.Fatal("multi_select must default to false")
	}
	if req.Options == nil || len(req.Options) != 0 {
		t.Fatalf("options %#v, want an empty list", req.Options)
	}
	if req.Context != "" || req.SourceAgent != "" || req.SessionID != "" || req.DefaultOptionID != "" {
		t.Fatalf("unset fields %+v", req)
	}
}

// A default applies only where a field is absent: an explicit false stays
// false, and an explicit value wins over the default.
func TestParseRequestKeepsExplicitValues(t *testing.T) {
	req, err := ParseRequest([]byte(`{
		"title":"Pick",
		"question":"Which?",
		"context":"  line one\nline two  ",
		"options":[{"id":"a","label":"A","description":"first"},{"id":"b","label":"B"}],
		"multi_select":false,
		"allow_free_text":false,
		"source_agent":"claude-code",
		"session_id":"sess-9",
		"timeout_sec":540,
		"default_option_id":"b"
	}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if req.AllowFreeText {
		t.Fatal("an explicit false must survive")
	}
	if req.MultiSelect {
		t.Fatal("an explicit false must survive")
	}
	if req.TimeoutSec != MaxTimeoutSec {
		t.Fatalf("timeout %d, want %d", req.TimeoutSec, MaxTimeoutSec)
	}
	if req.Context != "  line one\nline two  " {
		t.Fatalf("context must be kept verbatim, got %q", req.Context)
	}
	if len(req.Options) != 2 || req.Options[0].Description != "first" || req.Options[1].Description != "" {
		t.Fatalf("options %+v", req.Options)
	}
	if req.SourceAgent != "claude-code" || req.SessionID != "sess-9" || req.DefaultOptionID != "b" {
		t.Fatalf("request %+v", req)
	}

	multi, err := ParseRequest([]byte(`{"title":"t","question":"q","multi_select":true}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !multi.MultiSelect {
		t.Fatal("an explicit true must survive")
	}
}

// A null value is refused rather than read as an absent or empty field.
func TestParseRequestRefusesNull(t *testing.T) {
	base := `"title":"t","question":"q"`
	for _, body := range []string{
		`null`,
		`{"title":"t","question":"q","context":null}`,
		`{"title":"t","question":"q","options":null}`,
		`{"title":"t","question":"q","multi_select":null}`,
		`{"title":"t","question":"q","allow_free_text":null}`,
		`{"title":"t","question":"q","source_agent":null}`,
		`{"title":"t","question":"q","session_id":null}`,
		`{"title":"t","question":"q","timeout_sec":null}`,
		`{"title":"t","question":"q","default_option_id":null}`,
		`{"title":null,"question":"q"}`,
		`{"title":"t","question":null}`,
		`{"` + base + `","options":[null]}`,
		`{"` + base + `","options":[{"id":"a","label":"A","description":null}]}`,
		`{"` + base + `","options":[{"id":"a","label":null}]}`,
	} {
		if _, err := ParseRequest([]byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", body, err)
		}
	}
}

func TestParseRequestTimeoutBounds(t *testing.T) {
	for _, c := range []struct {
		body string
		want int
	}{
		{`{"title":"t","question":"q","timeout_sec":1}`, 1},
		{`{"title":"t","question":"q","timeout_sec":300}`, 300},
		{`{"title":"t","question":"q","timeout_sec":540}`, 540},
	} {
		req, err := ParseRequest([]byte(c.body))
		if err != nil {
			t.Errorf("%s: %v", c.body, err)
			continue
		}
		if req.TimeoutSec != c.want {
			t.Errorf("%s: timeout %d, want %d", c.body, req.TimeoutSec, c.want)
		}
	}
	for _, body := range []string{
		`{"title":"t","question":"q","timeout_sec":0}`,
		`{"title":"t","question":"q","timeout_sec":-1}`,
		`{"title":"t","question":"q","timeout_sec":541}`,
		`{"title":"t","question":"q","timeout_sec":3600}`,
		`{"title":"t","question":"q","timeout_sec":1.5}`,
		`{"title":"t","question":"q","timeout_sec":1e3}`,
		`{"title":"t","question":"q","timeout_sec":"300"}`,
		`{"title":"t","question":"q","timeout_sec":true}`,
	} {
		if _, err := ParseRequest([]byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", body, err)
		}
	}
}

func TestParseRequestRequiresTitleAndQuestion(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"question":"q"}`,
		`{"title":"t"}`,
		`{"title":"   ","question":"q"}`,
		`{"title":"t","question":"\t\n "}`,
		`{"title":7,"question":"q"}`,
		`{"title":"t","question":["q"]}`,
	} {
		if _, err := ParseRequest([]byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", body, err)
		}
	}
}

func TestParseRequestOptions(t *testing.T) {
	ok := `{"title":"t","question":"q","options":[{"id":"a","label":"A"},{"id":"b","label":"B","description":"d"}]}`
	req, err := ParseRequest([]byte(ok))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(req.Options) != 2 || req.Options[1].ID != "b" || req.Options[1].Description != "d" {
		t.Fatalf("options %+v", req.Options)
	}
	for _, body := range []string{
		`{"title":"t","question":"q","options":{}}`,
		`{"title":"t","question":"q","options":"a"}`,
		`{"title":"t","question":"q","options":["a"]}`,
		`{"title":"t","question":"q","options":[{"label":"A"}]}`,
		`{"title":"t","question":"q","options":[{"id":"a"}]}`,
		`{"title":"t","question":"q","options":[{"id":" ","label":"A"}]}`,
		`{"title":"t","question":"q","options":[{"id":"a","label":"  "}]}`,
		`{"title":"t","question":"q","options":[{"id":"a","label":"A"},{"id":"a","label":"B"}]}`,
		`{"title":"t","question":"q","options":[{"id":1,"label":"A"}]}`,
		`{"title":"t","question":"q","options":[{"id":"a","label":"A"}],"default_option_id":"z"}`,
		`{"title":"t","question":"q","default_option_id":"a"}`,
	} {
		if _, err := ParseRequest([]byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", body, err)
		}
	}
}

func TestParseRequestFreeTextNeedsOptions(t *testing.T) {
	if _, err := ParseRequest([]byte(`{"title":"t","question":"q","allow_free_text":false}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("free text disabled without options: %v", err)
	}
	if _, err := ParseRequest([]byte(`{"title":"t","question":"q","allow_free_text":false,"options":[{"id":"a","label":"A"}]}`)); err != nil {
		t.Fatalf("free text disabled with an option: %v", err)
	}
}

func TestParseRequestRejectsNonObjects(t *testing.T) {
	for _, body := range []string{
		``,
		`[]`,
		`"t"`,
		`7`,
		`{`,
		`{"title":"t","question":"q"} {}`,
		`{"title":"t","question":"q",}`,
	} {
		if _, err := ParseRequest([]byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v, want ErrInvalid", body, err)
		}
	}
}

// An unknown field is ignored, so a newer adapter can add one without
// breaking an older server.
func TestParseRequestIgnoresUnknownFields(t *testing.T) {
	req, err := ParseRequest([]byte(`{"title":"t","question":"q","future_field":{"a":1}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if req.Title != "t" || req.TimeoutSec != DefaultTimeoutSec {
		t.Fatalf("request %+v", req)
	}
}

func TestValidateRequest(t *testing.T) {
	for _, c := range []struct {
		name string
		req  Request
	}{
		{"no title", Request{Question: "q", AllowFreeText: true}},
		{"blank title", Request{Title: "  ", Question: "q", AllowFreeText: true}},
		{"no question", Request{Title: "t", AllowFreeText: true}},
		{"timeout over the cap", Request{Title: "t", Question: "q", AllowFreeText: true, TimeoutSec: MaxTimeoutSec + 1}},
		{"negative timeout", Request{Title: "t", Question: "q", AllowFreeText: true, TimeoutSec: -1}},
		{"no option and no free text", Request{Title: "t", Question: "q"}},
		{"option without an id", Request{Title: "t", Question: "q", AllowFreeText: true, Options: []Option{{Label: "A"}}}},
		{"option without a label", Request{Title: "t", Question: "q", AllowFreeText: true, Options: []Option{{ID: "a"}}}},
		{"duplicate option id", Request{Title: "t", Question: "q", AllowFreeText: true, Options: []Option{{ID: "a", Label: "A"}, {ID: "a", Label: "B"}}}},
		{"default option not offered", Request{Title: "t", Question: "q", AllowFreeText: true, DefaultOptionID: "z"}},
	} {
		if err := c.req.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", c.name, err)
		}
	}
	// A zero timeout means the default, so a literal may leave it out.
	if err := (Request{Title: "t", Question: "q", AllowFreeText: true}).Validate(); err != nil {
		t.Errorf("a minimal literal: %v", err)
	}
}

func TestValidateAnswer(t *testing.T) {
	single := Request{
		Title: "t", Question: "q", AllowFreeText: true, TimeoutSec: 300,
		Options: []Option{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}},
	}
	multi := single
	multi.MultiSelect = true
	noText := single
	noText.AllowFreeText = false

	for _, c := range []struct {
		name string
		req  Request
		ans  Answer
	}{
		{"unknown option", single, Answer{SelectedOptionIDs: []string{"z"}}},
		{"empty option id", single, Answer{SelectedOptionIDs: []string{""}}},
		{"two options on a single select", single, Answer{SelectedOptionIDs: []string{"a", "b"}}},
		{"text when text is disabled", noText, Answer{FreeText: "hello"}},
		{"text added when text is disabled", noText, Answer{SelectedOptionIDs: []string{"a"}, FreeText: "hello"}},
		{"nothing", single, Answer{}},
		{"blank text only", single, Answer{FreeText: " \t\n "}},
	} {
		if err := c.req.ValidateAnswer(c.ans); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", c.name, err)
		}
	}

	got, err := single.normalizeAnswer(Answer{SelectedOptionIDs: []string{"a"}, FreeText: "  note  "})
	if err != nil {
		t.Fatalf("an option with text: %v", err)
	}
	if len(got.SelectedOptionIDs) != 1 || got.SelectedOptionIDs[0] != "a" || got.FreeText != "note" {
		t.Fatalf("normalized %+v", got)
	}

	got, err = multi.normalizeAnswer(Answer{SelectedOptionIDs: []string{"b", "a", "b"}})
	if err != nil {
		t.Fatalf("multi select: %v", err)
	}
	if len(got.SelectedOptionIDs) != 2 || got.SelectedOptionIDs[0] != "b" || got.SelectedOptionIDs[1] != "a" {
		t.Fatalf("multi select must keep first-seen order and drop repeats: %v", got.SelectedOptionIDs)
	}

	got, err = single.normalizeAnswer(Answer{FreeText: "only text"})
	if err != nil {
		t.Fatalf("free text alone: %v", err)
	}
	if got.SelectedOptionIDs == nil || len(got.SelectedOptionIDs) != 0 {
		t.Fatalf("selected must be an empty list, not nil: %#v", got.SelectedOptionIDs)
	}

	if err := noText.ValidateAnswer(Answer{SelectedOptionIDs: []string{"a"}}); err != nil {
		t.Fatalf("an option with text disabled: %v", err)
	}
}

// An error message names the field, never the question or the reply.
func TestInvalidErrorsNameNoContent(t *testing.T) {
	_, err := ParseRequest([]byte(`{"title":"SECRET-TITLE","question":"SECRET-QUESTION","timeout_sec":0}`))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("parse: %v", err)
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks request content: %v", err)
	}
	req := Request{Title: "SECRET-TITLE", Question: "SECRET-QUESTION", AllowFreeText: false}
	if err := req.ValidateAnswer(Answer{FreeText: "SECRET-REPLY"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("answer: %v", err)
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks request content: %v", err)
	}
}
