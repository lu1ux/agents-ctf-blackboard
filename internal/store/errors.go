package store

import "errors"

// Sentinel errors surfaced by the store; the HTTP and MCP layers map these
// to status codes / tool errors. Messages are filled by the caller.
var (
	ErrNotFound         = errors.New("not found")
	ErrConflict         = errors.New("conflict")
	ErrForbidden        = errors.New("forbidden")
	ErrInvalid          = errors.New("invalid")
	ErrDuplicateRequest = errors.New("duplicate request")
	ErrVersionConflict  = errors.New("version conflict")
)
