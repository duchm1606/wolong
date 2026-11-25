package core

import "fmt"

// Kind classifies a structured Core error so callers (the Operator API in a
// later stage, connector workers) can map it without string matching.
type Kind int

const (
	// KindInvalid: the request is malformed (HTTP 400 analogue).
	KindInvalid Kind = iota + 1
	// KindDenied: principal, principalKind, surface or authority forbids it (403).
	KindDenied
	// KindConflict: ledger state or revision no longer matches (409).
	KindConflict
	// KindNotFound: the subject does not exist (404).
	KindNotFound
)

func (k Kind) String() string {
	switch k {
	case KindInvalid:
		return "invalid"
	case KindDenied:
		return "denied"
	case KindConflict:
		return "conflict"
	case KindNotFound:
		return "not_found"
	}
	return "unknown"
}

// Error is Core's structured failure. Code is a stable machine string.
type Error struct {
	Kind    Kind
	Code    string
	Message string

	// persist marks a failure whose audit rows must still commit: a denial
	// is itself a ledger fact and is recorded even though no state changed.
	persist bool
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s: %s", e.Kind, e.Code, e.Message) }

func invalid(code, format string, a ...any) *Error {
	return &Error{Kind: KindInvalid, Code: code, Message: fmt.Sprintf(format, a...)}
}

func notFound(code, format string, a ...any) *Error {
	return &Error{Kind: KindNotFound, Code: code, Message: fmt.Sprintf(format, a...)}
}
