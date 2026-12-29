package decision

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ParseRequest decodes one ask_human request body strictly and returns it in
// normalized form.
//
// Defaults apply only where a field is absent: an explicit false stays false,
// and an explicit zero timeout is refused rather than replaced by the default.
// A null value for any field is refused, as is a body that is not a JSON
// object. Unknown fields are ignored so a newer adapter can add one without
// breaking an older server. Every text field is sanitized before it is
// returned, so no ANSI sequence, control character or bidirectional override
// reaches the desktop.
func ParseRequest(data []byte) (Request, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return Request{}, invalidf("request body is not a JSON object")
	}
	if fields == nil {
		return Request{}, invalidf("request body is null")
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if isNull(fields[name]) {
			return Request{}, invalidf("%s must not be null", name)
		}
	}

	req := Request{Options: []Option{}, AllowFreeText: true, TimeoutSec: DefaultTimeoutSec}
	for _, f := range []struct {
		name string
		into *string
		trim bool
	}{
		{"title", &req.Title, true},
		{"question", &req.Question, true},
		{"context", &req.Context, false},
		{"source_agent", &req.SourceAgent, true},
		{"session_id", &req.SessionID, true},
		{"default_option_id", &req.DefaultOptionID, true},
	} {
		raw, ok := fields[f.name]
		if !ok {
			continue
		}
		s, err := jsonString(f.name, raw)
		if err != nil {
			return Request{}, err
		}
		s = sanitizeText(s)
		if f.trim {
			s = strings.TrimSpace(s)
		}
		*f.into = s
	}
	if raw, ok := fields["multi_select"]; ok {
		b, err := jsonBool("multi_select", raw)
		if err != nil {
			return Request{}, err
		}
		req.MultiSelect = b
	}
	if raw, ok := fields["allow_free_text"]; ok {
		b, err := jsonBool("allow_free_text", raw)
		if err != nil {
			return Request{}, err
		}
		req.AllowFreeText = b
	}
	if raw, ok := fields["timeout_sec"]; ok {
		sec, err := jsonInt("timeout_sec", raw)
		if err != nil {
			return Request{}, err
		}
		if sec == 0 {
			return Request{}, invalidf("timeout_sec must be a positive integer: 0 is not a default, omit the field to get %d", DefaultTimeoutSec)
		}
		if sec < 0 || sec > MaxTimeoutSec {
			return Request{}, invalidf("timeout_sec must be between 1 and %d seconds, got %d", MaxTimeoutSec, sec)
		}
		req.TimeoutSec = sec
	}
	if raw, ok := fields["options"]; ok {
		options, err := jsonOptions(raw)
		if err != nil {
			return Request{}, err
		}
		req.Options = options
	}
	if err := req.Validate(); err != nil {
		return Request{}, err
	}
	return req, nil
}

// sanitized returns req with every text field stripped of escape sequences,
// control characters and bidirectional overrides. ParseRequest already does
// this; the queue applies it as well, so a caller that builds a Request
// literal cannot put them in front of the person either.
func (r Request) sanitized() Request {
	r.Title = sanitizeText(r.Title)
	r.Question = sanitizeText(r.Question)
	r.Context = sanitizeText(r.Context)
	r.SourceAgent = sanitizeText(r.SourceAgent)
	r.SessionID = sanitizeText(r.SessionID)
	r.DefaultOptionID = strings.TrimSpace(sanitizeText(r.DefaultOptionID))
	options := make([]Option, len(r.Options))
	for i, o := range r.Options {
		options[i] = Option{
			ID:          strings.TrimSpace(sanitizeText(o.ID)),
			Label:       sanitizeText(o.Label),
			Description: sanitizeText(o.Description),
		}
	}
	r.Options = options
	return r
}

// Validate reports whether the request satisfies the contract: a title and a
// question that are non-empty once trimmed, options with unique non-empty IDs
// and labels, a default option that names one of them, a timeout within
// MaxTimeoutSec (0 meaning the default), and options whenever free text is
// disabled.
func (r Request) Validate() error {
	if strings.TrimSpace(r.Title) == "" {
		return invalidf("title is required")
	}
	if strings.TrimSpace(r.Question) == "" {
		return invalidf("question is required")
	}
	if r.TimeoutSec < 0 || r.TimeoutSec > MaxTimeoutSec {
		return invalidf("timeout_sec must be between 1 and %d seconds, got %d", MaxTimeoutSec, r.TimeoutSec)
	}
	ids := make(map[string]bool, len(r.Options))
	for i, o := range r.Options {
		id := strings.TrimSpace(o.ID)
		if id == "" {
			return invalidf("options[%d].id must not be empty", i)
		}
		if strings.TrimSpace(o.Label) == "" {
			return invalidf("options[%d].label must not be empty", i)
		}
		if ids[id] {
			return invalidf("duplicate option id %q", id)
		}
		ids[id] = true
	}
	if r.DefaultOptionID != "" && !ids[strings.TrimSpace(r.DefaultOptionID)] {
		return invalidf("default_option_id %q is not one of the options", r.DefaultOptionID)
	}
	if !r.AllowFreeText && len(r.Options) == 0 {
		return invalidf("allow_free_text is false, so at least one option is required")
	}
	return nil
}

// ValidateAnswer reports whether a is a legal answer to r: every selected ID
// names an option of the request, single select takes at most one, text is
// only sent where free text is allowed, and an answer carries at least one
// option or non-empty text.
func (r Request) ValidateAnswer(a Answer) error {
	_, err := r.normalizeAnswer(a)
	return err
}

// normalizeAnswer checks a against r and returns it the way the queue stores
// it: repeats collapsed to one ID in first-seen order, free text sanitized
// and trimmed, and selected_option_ids never nil. An option ID is sanitized
// the same way the request's own IDs were, so a reply that repeats one still
// matches it.
func (r Request) normalizeAnswer(a Answer) (Answer, error) {
	ids := make(map[string]bool, len(r.Options))
	for _, o := range r.Options {
		ids[strings.TrimSpace(sanitizeText(o.ID))] = true
	}
	selected := make([]string, 0, len(a.SelectedOptionIDs))
	seen := make(map[string]bool, len(a.SelectedOptionIDs))
	for _, raw := range a.SelectedOptionIDs {
		id := strings.TrimSpace(sanitizeText(raw))
		if !ids[id] {
			return Answer{}, invalidf("option %q is not one of the request's options", sanitizeText(raw))
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		selected = append(selected, id)
	}
	if !r.MultiSelect && len(selected) > 1 {
		return Answer{}, invalidf("the request is single select, got %d options", len(selected))
	}
	text := strings.TrimSpace(sanitizeText(a.FreeText))
	if text != "" && !r.AllowFreeText {
		return Answer{}, invalidf("the request does not allow free text")
	}
	if len(selected) == 0 && text == "" {
		return Answer{}, invalidf("an answer needs a selected option or free text")
	}
	return Answer{SelectedOptionIDs: selected, FreeText: text}, nil
}

// invalidf wraps ErrInvalid with a reason that names no question content.
func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func isNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

func jsonString(name string, raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", invalidf("%s must be a string", name)
	}
	return s, nil
}

func jsonBool(name string, raw json.RawMessage) (bool, error) {
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, invalidf("%s must be true or false", name)
	}
	return b, nil
}

// jsonInt reads a whole number. A fractional or exponent form (1.5, 1e3) is
// refused rather than rounded: a timeout is a number of seconds, not a float.
func jsonInt(name string, raw json.RawMessage) (int, error) {
	text := string(bytes.TrimSpace(raw))
	if !isIntegerLiteral(text) {
		return 0, invalidf("%s must be a whole number", name)
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0, invalidf("%s is out of range", name)
	}
	return n, nil
}

func isIntegerLiteral(text string) bool {
	i := 0
	if text != "" && text[0] == '-' {
		i = 1
	}
	if i >= len(text) {
		return false
	}
	for ; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

// jsonOptions reads the option array. Each entry is an object with a
// non-empty id and label and an optional description; null anywhere is
// refused.
func jsonOptions(raw json.RawMessage) ([]Option, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, invalidf("options must be an array")
	}
	out := make([]Option, 0, len(items))
	for i, itemRaw := range items {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(itemRaw, &fields); err != nil || fields == nil {
			return nil, invalidf("options[%d] must be an object", i)
		}
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if isNull(fields[name]) {
				return nil, invalidf("options[%d].%s must not be null", i, name)
			}
		}
		idRaw, ok := fields["id"]
		if !ok {
			return nil, invalidf("options[%d] needs an id", i)
		}
		id, err := jsonString(fmt.Sprintf("options[%d].id", i), idRaw)
		if err != nil {
			return nil, err
		}
		labelRaw, ok := fields["label"]
		if !ok {
			return nil, invalidf("options[%d] needs a label", i)
		}
		label, err := jsonString(fmt.Sprintf("options[%d].label", i), labelRaw)
		if err != nil {
			return nil, err
		}
		opt := Option{
			ID:    strings.TrimSpace(sanitizeText(id)),
			Label: strings.TrimSpace(sanitizeText(label)),
		}
		if descRaw, ok := fields["description"]; ok {
			desc, err := jsonString(fmt.Sprintf("options[%d].description", i), descRaw)
			if err != nil {
				return nil, err
			}
			opt.Description = sanitizeText(desc)
		}
		out = append(out, opt)
	}
	return out, nil
}
