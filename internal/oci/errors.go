// Package oci holds what the Oracle Cloud Infrastructure stand-ins share:
// request signatures, errors, OCIDs, strict request bodies, pages of a list,
// retry tokens, etags, tags and changes that finish after reads.
package oci

import (
	"cmp"
	"fmt"
	"net/http"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/squall/fault"
)

// Error is an OCI API error, answered as {"code": ..., "message": ...}.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message) }

// Errorf returns an error with status, code and a formatted message.
func Errorf(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// NotAuthenticated is OCI's answer to a request without a valid signature.
func NotAuthenticated() *Error {
	return Errorf(http.StatusUnauthorized, "NotAuthenticated",
		"The required information to complete authentication was not provided or was incorrect.")
}

// NotFound is OCI's answer to a resource that does not exist or that the
// caller may not see.
func NotFound() *Error {
	return Errorf(http.StatusNotFound, "NotAuthorizedOrNotFound", "Authorization failed or requested resource not found.")
}

// InvalidParameter rejects a request field or parameter.
func InvalidParameter(format string, args ...any) *Error {
	return Errorf(http.StatusBadRequest, "InvalidParameter", format, args...)
}

// MissingParameter rejects a request that lacks a required parameter.
func MissingParameter(name string) *Error {
	return Errorf(http.StatusBadRequest, "MissingParameter", "Missing required parameter '%s'.", name)
}

// CannotParseRequest rejects a body that is not the JSON the call takes.
func CannotParseRequest(format string, args ...any) *Error {
	return Errorf(http.StatusBadRequest, "CannotParseRequest", format, args...)
}

// RelatedNotFound rejects a request that names another resource that does
// not exist or that the caller may not use.
func RelatedNotFound(format string, args ...any) *Error {
	return Errorf(http.StatusBadRequest, "RelatedResourceNotAuthorizedOrNotFound", format, args...)
}

// Conflict refuses a change that conflicts with other resources.
func Conflict(format string, args ...any) *Error {
	return Errorf(http.StatusConflict, "Conflict", format, args...)
}

// IncorrectState refuses a change the resource's state does not allow.
func IncorrectState(format string, args ...any) *Error {
	return Errorf(http.StatusConflict, "IncorrectState", format, args...)
}

// LimitExceeded refuses a create over a service limit.
func LimitExceeded(format string, args ...any) *Error {
	return Errorf(http.StatusBadRequest, "LimitExceeded", format, args...)
}

// NoEtagMatch refuses a change whose If-Match header is not the resource's
// etag, with the message OCI's API error reference gives.
func NoEtagMatch() *Error {
	return Errorf(http.StatusPreconditionFailed, "NoEtagMatch", "The ETag specified in the request does not match the ETag for the resource.")
}

// Unimplemented answers a call the stand-in does not serve.
func Unimplemented(r *http.Request) *Error {
	return Errorf(http.StatusNotFound, "NotFound", "squall: %s %s is not implemented", r.Method, r.URL.Path)
}

var statusCodes = map[int]string{
	http.StatusBadRequest:          "InvalidParameter",
	http.StatusUnauthorized:        "NotAuthenticated",
	http.StatusForbidden:           "NotAllowed",
	http.StatusNotFound:            "NotAuthorizedOrNotFound",
	http.StatusConflict:            "Conflict",
	http.StatusPreconditionFailed:  "NoEtagMatch",
	http.StatusTooManyRequests:     "TooManyRequests",
	http.StatusInternalServerError: "InternalServerError",
	http.StatusNotImplemented:      "MethodNotImplemented",
	http.StatusServiceUnavailable:  "ServiceUnavailable",
}

// FaultError is the error an injected fault answers with. A reason the
// fault package uses by default gives way to OCI's code for the status;
// another reason is the code, capitalized.
func FaultError(f fault.Fault) *Error {
	status := cmp.Or(f.Status, http.StatusServiceUnavailable)
	code := cmp.Or(statusCodes[status], "InternalServerError")
	switch f.Reason {
	case "", "backendError", "rateLimitExceeded":
	default:
		r, n := utf8.DecodeRuneInString(f.Reason)
		code = string(unicode.ToUpper(r)) + f.Reason[n:]
	}
	return &Error{Status: status, Code: code, Message: f.ErrorMessage()}
}

// WriteError answers with e.
func WriteError(w http.ResponseWriter, e *Error) {
	WriteJSON(w, e.Status, map[string]string{"code": e.Code, "message": e.Message})
}
