// Package rpccode holds Google's mapping of HTTP statuses to google.rpc.Code,
// which the Google stand-ins answer errors and failed operations with.
package rpccode

import (
	"net/http"

	"github.com/parallelworks/squall/fault"
)

// fromHTTP follows Google's HTTP mapping of google.rpc.Code.
var fromHTTP = map[int]fault.RPCCode{
	http.StatusBadRequest:          fault.CodeInvalidArgument,
	http.StatusUnauthorized:        fault.CodeUnauthenticated,
	http.StatusForbidden:           fault.CodePermissionDenied,
	http.StatusNotFound:            fault.CodeNotFound,
	http.StatusConflict:            fault.CodeAlreadyExists,
	http.StatusPreconditionFailed:  fault.CodeFailedPrecondition,
	http.StatusTooManyRequests:     fault.CodeResourceExhausted,
	499:                            fault.CodeCancelled,
	http.StatusInternalServerError: fault.CodeInternal,
	http.StatusNotImplemented:      fault.CodeUnimplemented,
	http.StatusServiceUnavailable:  fault.CodeUnavailable,
	http.StatusGatewayTimeout:      fault.CodeDeadlineExceeded,
}

// FromHTTP is the code an error with HTTP status carries: INTERNAL for another
// server error, and UNKNOWN for another status.
func FromHTTP(status int) fault.RPCCode {
	if c, ok := fromHTTP[status]; ok {
		return c
	}
	if status >= 500 {
		return fault.CodeInternal
	}
	return fault.CodeUnknown
}

// Of is chosen, or the code status maps to when chosen is [fault.CodeOK]. A
// code google.rpc.Code does not define is UNKNOWN, since a client cannot
// parse an error whose status names no code.
func Of(status int, chosen fault.RPCCode) fault.RPCCode {
	switch {
	case chosen == fault.CodeOK:
		return FromHTTP(status)
	case chosen < fault.CodeOK || chosen > fault.CodeUnauthenticated:
		return fault.CodeUnknown
	}
	return chosen
}
