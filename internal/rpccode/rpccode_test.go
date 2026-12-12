package rpccode_test

import (
	"net/http"
	"testing"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/rpccode"
)

func TestFromHTTP(t *testing.T) {
	for status, want := range map[int]fault.RPCCode{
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
		http.StatusBadGateway:          fault.CodeInternal,
		http.StatusTeapot:              fault.CodeUnknown,
		http.StatusGone:                fault.CodeUnknown,
	} {
		if got := rpccode.FromHTTP(status); got != want {
			t.Errorf("FromHTTP(%d) = %v, want %v", status, got, want)
		}
	}
}

func TestOfPrefersTheChosenCode(t *testing.T) {
	if got := rpccode.Of(http.StatusConflict, fault.CodeOK); got != fault.CodeAlreadyExists {
		t.Errorf("Of(409, OK) = %v, want ALREADY_EXISTS", got)
	}
	if got := rpccode.Of(http.StatusConflict, fault.CodeAborted); got != fault.CodeAborted {
		t.Errorf("Of(409, ABORTED) = %v, want ABORTED", got)
	}
	if got := rpccode.Of(http.StatusInternalServerError, fault.CodeUnknown); got != fault.CodeUnknown {
		t.Errorf("Of(500, UNKNOWN) = %v, want UNKNOWN", got)
	}
	for _, undefined := range []fault.RPCCode{17, -1, 99} {
		if got := rpccode.Of(http.StatusConflict, undefined); got != fault.CodeUnknown {
			t.Errorf("Of(409, %d) = %v, want UNKNOWN", int(undefined), got)
		}
	}
	if got := rpccode.Of(http.StatusUnauthorized, fault.CodeUnauthenticated); got != fault.CodeUnauthenticated {
		t.Errorf("Of(401, UNAUTHENTICATED) = %v, want UNAUTHENTICATED, the last code", got)
	}
}
