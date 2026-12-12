package fault

import (
	"fmt"
	"net/http"
)

// RPCCode is a google.rpc.Code, the canonical error code of Google APIs,
// which a long-running operation ends with and an error's status names. A
// stand-in reports a code google.rpc.Code does not define, such as 17, as
// UNKNOWN, so a client still reads the error.
type RPCCode int

// The codes of google.rpc.Code. CodeOK, the zero value, leaves a fault's code
// to its Status.
const (
	CodeOK RPCCode = iota
	CodeCancelled
	CodeUnknown
	CodeInvalidArgument
	CodeDeadlineExceeded
	CodeNotFound
	CodeAlreadyExists
	CodePermissionDenied
	CodeResourceExhausted
	CodeFailedPrecondition
	CodeAborted
	CodeOutOfRange
	CodeUnimplemented
	CodeInternal
	CodeUnavailable
	CodeDataLoss
	CodeUnauthenticated
)

// rpcCodes are each code's name and the HTTP status Google sends it as, from google/rpc/code.proto.
var rpcCodes = [...]struct {
	name   string
	status int
}{
	CodeOK:                 {"OK", http.StatusOK},
	CodeCancelled:          {"CANCELLED", 499},
	CodeUnknown:            {"UNKNOWN", http.StatusInternalServerError},
	CodeInvalidArgument:    {"INVALID_ARGUMENT", http.StatusBadRequest},
	CodeDeadlineExceeded:   {"DEADLINE_EXCEEDED", http.StatusGatewayTimeout},
	CodeNotFound:           {"NOT_FOUND", http.StatusNotFound},
	CodeAlreadyExists:      {"ALREADY_EXISTS", http.StatusConflict},
	CodePermissionDenied:   {"PERMISSION_DENIED", http.StatusForbidden},
	CodeResourceExhausted:  {"RESOURCE_EXHAUSTED", http.StatusTooManyRequests},
	CodeFailedPrecondition: {"FAILED_PRECONDITION", http.StatusBadRequest},
	CodeAborted:            {"ABORTED", http.StatusConflict},
	CodeOutOfRange:         {"OUT_OF_RANGE", http.StatusBadRequest},
	CodeUnimplemented:      {"UNIMPLEMENTED", http.StatusNotImplemented},
	CodeInternal:           {"INTERNAL", http.StatusInternalServerError},
	CodeUnavailable:        {"UNAVAILABLE", http.StatusServiceUnavailable},
	CodeDataLoss:           {"DATA_LOSS", http.StatusInternalServerError},
	CodeUnauthenticated:    {"UNAUTHENTICATED", http.StatusUnauthorized},
}

// String is the code's name, such as "ABORTED".
func (c RPCCode) String() string {
	if c >= 0 && int(c) < len(rpcCodes) {
		return rpcCodes[c].name
	}
	return fmt.Sprintf("RPCCode(%d)", int(c))
}

// HTTPStatus is the HTTP status Google sends c as, such as 409 for ABORTED,
// or 500 for a code google.rpc.Code does not define.
func (c RPCCode) HTTPStatus() int {
	if c >= 0 && int(c) < len(rpcCodes) {
		return rpcCodes[c].status
	}
	return http.StatusInternalServerError
}
