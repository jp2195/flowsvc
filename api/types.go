package api

import (
	"encoding/json"
	"net/http"
)

// ErrorResponse is the contract's error body.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody is an error's machine-readable code and human-readable message.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error codes, as the contract's ErrorResponse enumerates them.
const (
	ErrInvalidParam  = "invalid_param"
	ErrUnauthorized  = "unauthorized"
	ErrForbidden     = "forbidden"
	ErrNotFound      = "not_found"
	ErrLimitExceeded = "limit_exceeded"
	ErrRateLimited   = "rate_limited"
	ErrInternal      = "internal"
	ErrUnavailable   = "unavailable"
)

// ModuleID is this module's identifier in a console's discovery.
const ModuleID = "flows"

// CapabilityExports is the capability /v1/module lists when POST
// /v1/exports can start an export.
const CapabilityExports = "exports"

// Module is the discovery document GET /v1/module answers with.
type Module struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Version      string   `json:"version"`
	APIBase      string   `json:"api_base"`
	UIEntry      *string  `json:"ui_entry"`
	Capabilities []string `json:"capabilities"`
	// Links are the other modules this one's screens link to, each
	// confirmed by its own discovery.
	Links []WireModuleLink `json:"links"`
}

// writeBody writes an encoded JSON body with status code.
func writeBody(w http.ResponseWriter, code int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

// writeJSON writes v as the response body with status code.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	// The status is already written; a failed write means the client left.
	_ = json.NewEncoder(w).Encode(v)
}
