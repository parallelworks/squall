package serviceusage

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/reason"
	"github.com/parallelworks/squall/internal/rpccode"
)

type apiError struct {
	Status   int
	Message  string
	Reason   string
	Metadata map[string]string
	// code, when set, is the google.rpc.Code the error carries in place of the one its status maps to.
	code fault.RPCCode
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Message) }

func invalid(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

func notFound(what string) *apiError {
	return &apiError{Status: http.StatusNotFound, Message: what + " not found."}
}

func failedPrecondition(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...), code: fault.CodeFailedPrecondition}
}

func unimplemented(r *http.Request) *apiError {
	return &apiError{Status: http.StatusNotFound, Message: "squall: " + r.Method + " " + r.URL.Path + " is not implemented"}
}

// unknownService is what the API answers for a service it does not know, or
// one the caller may not see.
func unknownService(name string) *apiError {
	return &apiError{
		Status:   http.StatusForbidden,
		Message:  fmt.Sprintf("Not found or permission denied for service(s): %s.", name),
		Reason:   "SERVICE_CONFIG_NOT_FOUND_OR_PERMISSION_DENIED",
		Metadata: map[string]string{"services": name},
	}
}

// permissionDenied is also the answer for a project the server does not
// hold, as the API gives no other for a project that does not exist.
func permissionDenied(perm, action string) *apiError {
	return &apiError{
		Status:   http.StatusForbidden,
		Message:  "Permission denied to " + action,
		Reason:   "AUTH_PERMISSION_DENIED",
		Metadata: map[string]string{"permission": perm},
	}
}

func faultError(f fault.Fault) *apiError {
	return &apiError{
		Status:  cmp.Or(f.Status, http.StatusServiceUnavailable),
		Message: f.ErrorMessage(),
		Reason:  reason.UpperSnake(f.Reason),
		code:    f.RPCCode,
	}
}

// rpcStatus holds the HTTP status in an error response but the rpc code in an operation.
type rpcStatus struct {
	Code    int          `json:"code"`
	Message string       `json:"message"`
	Status  string       `json:"status,omitzero"`
	Details []*errorInfo `json:"details,omitzero"`
}

type errorInfo struct {
	Type     string            `json:"@type"`
	Reason   string            `json:"reason"`
	Domain   string            `json:"domain"`
	Metadata map[string]string `json:"metadata,omitzero"`
}

func (e *apiError) details() []*errorInfo {
	if e.Reason == "" {
		return nil
	}
	return []*errorInfo{{Type: "type.googleapis.com/google.rpc.ErrorInfo", Reason: e.Reason, Domain: service, Metadata: e.Metadata}}
}

func (e *apiError) operationStatus() *rpcStatus {
	return &rpcStatus{Code: int(rpccode.Of(e.Status, e.code)), Message: e.Message, Details: e.details()}
}

func writeError(w http.ResponseWriter, e *apiError) {
	writeJSON(w, e.Status, struct {
		Error rpcStatus `json:"error"`
	}{rpcStatus{Code: e.Status, Message: e.Message, Status: rpccode.Of(e.Status, e.code).String(), Details: e.details()}})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		panic("squall: encoding a response: " + err.Error())
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	// Once the status is sent, a client that went away is all a write error can mean.
	_, _ = w.Write(b)
}
