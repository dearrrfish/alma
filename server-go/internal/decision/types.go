// Package decision is the ask_human decision service: one authoritative
// queue per Alma server instance. An agent — Alma's own, or a Herdr-hosted
// Claude Code or Codex through its stdio MCP adapter — enqueues a request and
// blocks until a person answers it, the deadline passes, the caller goes away
// or the service shuts down. The desktop app reads a snapshot of what is
// pending and answers or cancels by request ID.
//
// Nothing is written to disk: a service restart fails every waiting call and
// the adapter does not replay it. Question text, options, commands and replies
// live in memory only and never reach a log or a broadcast event; an Event
// carries the instance ID, the revision, the request ID and the pending count.
//
// Request is the normalized form of one ask_human call. ParseRequest decodes a
// request body strictly (rejecting a null value and an explicit zero timeout,
// and applying the documented defaults only where a field is absent) and
// returns that form, so a caller that builds a Request literal is responsible
// for setting AllowFreeText and TimeoutSec itself.
package decision

import (
	"encoding/json"
	"errors"
	"time"
)

// Statuses a decision ends in. Every business terminal state reports one of
// these; a protocol failure (an invalid request, a full queue, a closed
// service) is an error instead and never fakes a human reply.
const (
	// StatusAnswered is an explicit submission by the person.
	StatusAnswered = "answered"
	// StatusCancelled is an explicit cancel, or a caller that went away.
	StatusCancelled = "cancelled"
	// StatusTimeout is a request whose deadline passed unanswered.
	StatusTimeout = "timeout"
)

// Event types published to the desktop over the decision channel.
const (
	EventCreated   = "decision:created"
	EventResolved  = "decision:resolved"
	EventCancelled = "decision:cancelled"
	EventExpired   = "decision:expired"
)

// Queue limits and defaults.
const (
	// DefaultCapacity is how many requests may wait at once when Config
	// leaves Capacity unset.
	DefaultCapacity = 128
	// DefaultTimeoutSec is the wait applied when a request names no timeout.
	DefaultTimeoutSec = 300
	// MaxTimeoutSec is the longest wait a request may ask for: nine minutes.
	// It is provisional and stays under the 600 second tool budget of Alma's
	// own MCP client and of the Claude Code and Codex configurations the
	// adapter documents, so a wait still ends before the caller gives up.
	MaxTimeoutSec = 540
	// DefaultTerminalCapacity is how many ended request IDs a queue remembers
	// at once, so a repeated submission is refused as a conflict rather than
	// as an unknown request.
	DefaultTerminalCapacity = 256
	// DefaultTerminalTTL is how long an ended request ID is remembered. Past
	// it, or once evicted, the ID is unknown again.
	DefaultTerminalTTL = 60 * time.Second
)

// Sentinel errors. Callers match them with errors.Is.
var (
	// ErrInvalid is a request or an answer that breaks the contract: a
	// missing title, an unknown option, an explicit zero timeout, free text
	// where free text is disabled, an answer with neither an option nor
	// text.
	ErrInvalid = errors.New("decision: invalid input")
	// ErrFull is a queue already holding Capacity requests.
	ErrFull = errors.New("decision: queue is full")
	// ErrNotFound is an ID this queue cannot place: one it never handed out,
	// or one whose terminal record has already been evicted. The person's UI
	// refreshes its snapshot and keeps the draft.
	ErrNotFound = errors.New("decision: no such pending request")
	// ErrConflict is a request that was pending and has ended — answered,
	// cancelled or expired — reported while its terminal record is still
	// remembered. A submission that arrives after the deadline ends the
	// request as a timeout and reports this too. The answer is never handed
	// to another request.
	ErrConflict = errors.New("decision: request is already finished")
	// ErrClosed is a queue that has been shut down.
	ErrClosed = errors.New("decision: queue is closed")
)

// Option is one choice offered to the person.
type Option struct {
	// ID is the value an answer names; unique within a request.
	ID string `json:"id"`
	// Label is what the person reads.
	Label string `json:"label"`
	// Description is optional extra text for the choice.
	Description string `json:"description,omitempty"`
}

// Request is one ask_human call in normalized form: defaults are already
// applied, so MultiSelect, AllowFreeText and TimeoutSec hold their effective
// values. ParseRequest produces it from a request body.
type Request struct {
	// Title and Question are required and non-empty once trimmed.
	Title    string `json:"title"`
	Question string `json:"question"`
	// Context is optional plain text, code or a command. It is never
	// logged or broadcast.
	Context string `json:"context,omitempty"`
	// Options is the choice list, empty when the person may only write
	// free text.
	Options []Option `json:"options"`
	// MultiSelect allows more than one option; single select takes at most
	// one.
	MultiSelect bool `json:"multi_select"`
	// AllowFreeText allows answering with text alone, or with text added to
	// the chosen options. False requires at least one option.
	AllowFreeText bool `json:"allow_free_text"`
	// SourceAgent and SessionID hint where the question came from. They are
	// display hints and prove no identity.
	SourceAgent string `json:"source_agent,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	// TimeoutSec counts from enqueue: queueing, pausing and switching
	// requests never restart it. 0 means DefaultTimeoutSec.
	TimeoutSec int `json:"timeout_sec"`
	// DefaultOptionID suggests an option when the deadline passes. It must
	// name one of Options, and it never authorizes anything.
	DefaultOptionID string `json:"default_option_id,omitempty"`
}

// Answer is a person's submission for one request.
type Answer struct {
	// SelectedOptionIDs names options of the request. An ID that is not one
	// of them is refused; repeats collapse to one.
	SelectedOptionIDs []string `json:"selected_option_ids"`
	// FreeText is text typed by the person; trimmed, and refused when the
	// request disabled free text.
	FreeText string `json:"free_text"`
}

// Result is the terminal outcome of one request, in the shape the MCP tool
// returns: four fields, always the same four.
type Result struct {
	// Status is StatusAnswered, StatusCancelled or StatusTimeout.
	Status string
	// SelectedOptionIDs is empty for a cancel, and holds the default option
	// (or nothing) for a timeout.
	SelectedOptionIDs []string
	// FreeText is empty for a cancel or a timeout.
	FreeText string
	// RespondedAt is when the server ended the request, in UTC.
	RespondedAt time.Time
}

// MarshalJSON writes the four fields the ask_human output schema names, with
// selected_option_ids always an array and responded_at in RFC 3339 UTC.
func (r Result) MarshalJSON() ([]byte, error) {
	selected := r.SelectedOptionIDs
	if selected == nil {
		selected = []string{}
	}
	return json.Marshal(struct {
		Status            string   `json:"status"`
		SelectedOptionIDs []string `json:"selected_option_ids"`
		FreeText          string   `json:"free_text"`
		RespondedAt       string   `json:"responded_at"`
	}{r.Status, selected, r.FreeText, r.RespondedAt.UTC().Format(time.RFC3339)})
}

// Item is one pending request as a snapshot reports it: the request itself,
// its ID, and the window it waits in.
type Item struct {
	Request
	// RequestID is the unguessable ID the answer and cancel endpoints take.
	RequestID string `json:"request_id"`
	// CreatedAt is when the request entered the queue; ExpiresAt is the
	// deadline the timeout is counted to.
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Snapshot is what is pending in one instance, in FIFO order.
type Snapshot struct {
	// InstanceID identifies the server instance the snapshot came from, so a
	// desktop that meets a new one resets its revision and its drafts.
	InstanceID string `json:"instance_id"`
	// Revision grows with every change to the queue: a snapshot with an
	// older revision than one already seen is ignored.
	Revision uint64 `json:"revision"`
	// Pending is never nil, so it marshals as an empty array.
	Pending []Item `json:"pending"`
}

// Event is one change notification on the decision channel. It carries no
// title, question, command or reply: the desktop reads those from a snapshot.
type Event struct {
	// Type is EventCreated, EventResolved, EventCancelled or EventExpired.
	Type string `json:"type"`
	// InstanceID is the queue's instance; Revision is the queue revision
	// after this change.
	InstanceID string `json:"instance_id"`
	Revision   uint64 `json:"revision"`
	// RequestID is the request that changed; PendingCount is how many wait
	// after the change.
	RequestID    string `json:"request_id"`
	PendingCount int    `json:"pending_count"`
}

// Config configures a Queue. Capacity and Publish are the two a caller
// normally sets; every other field has a working default.
type Config struct {
	// Capacity is how many requests may wait at once; 0 is DefaultCapacity.
	Capacity int
	// TerminalCapacity bounds how many ended request IDs the queue remembers
	// so a repeat submission is refused with ErrConflict instead of
	// ErrNotFound; 0 is DefaultTerminalCapacity.
	TerminalCapacity int
	// TerminalTTL is how long an ended request ID is remembered; 0 is
	// DefaultTerminalTTL. An ID past its TTL, or evicted by TerminalCapacity,
	// is unknown again.
	TerminalTTL time.Duration
	// Publish receives every queue event, with no lock held and in revision
	// order. It must not block; nil discards events.
	Publish func(Event)
	// InstanceID identifies this server instance; empty generates one.
	InstanceID string
	// Now is the clock the queue reads; nil is time.Now.
	Now func() time.Time
	// AfterFunc arms the deadline timer of one request and returns its stop
	// function; nil is time.AfterFunc. Tests inject a fake clock here.
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
	// Escalate is told when a request expires unanswered; nil does nothing.
	Escalate EscalationHook
	// EscalationTimeout bounds one Escalate call; 0 is
	// DefaultEscalationTimeout.
	EscalationTimeout time.Duration
	// MaxEscalations bounds how many Escalate calls run at once; 0 is
	// DefaultMaxEscalations.
	MaxEscalations int
}
