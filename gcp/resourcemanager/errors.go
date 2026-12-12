package resourcemanager

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/reason"
	"github.com/parallelworks/squall/internal/rpccode"
)

type apiError struct {
	Status   int
	Message  string
	Reason   string
	Domain   string
	Metadata map[string]string
	// code, when set, is the google.rpc.Code the error carries in place of the one its status maps to.
	code fault.RPCCode
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Message) }

func invalid(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

func unimplemented(r *http.Request) *apiError {
	return &apiError{Status: http.StatusNotFound, Message: "squall: " + r.Method + " " + r.URL.Path + " is not implemented"}
}

// aborted is the error setIamPolicy answers a stale etag with.
func aborted() *apiError {
	return &apiError{
		Status:  http.StatusConflict,
		Message: "There were concurrent policy changes. Please retry the whole read-modify-write with exponential backoff.",
		code:    fault.CodeAborted,
	}
}

func faultError(f fault.Fault) *apiError {
	return &apiError{
		Status:  cmp.Or(f.Status, http.StatusServiceUnavailable),
		Message: f.ErrorMessage(),
		Reason:  reason.UpperSnake(f.Reason),
		Domain:  service,
		code:    f.RPCCode,
	}
}

// permissionDenied is also the answer for a project the server does not hold,
// as the API gives no other for a project that does not exist.
func permissionDenied(perm, resource string) *apiError {
	if perm == "" {
		return &apiError{Status: http.StatusForbidden, Message: "The caller does not have permission"}
	}
	perm, _, _ = strings.Cut(perm, "|")
	full := "//" + service + "/" + resource
	return &apiError{
		Status:   http.StatusForbidden,
		Message:  fmt.Sprintf("Permission '%s' denied on resource '%s' (or it may not exist).", perm, full),
		Reason:   "IAM_PERMISSION_DENIED",
		Domain:   "iam.googleapis.com",
		Metadata: map[string]string{"permission": perm, "resource": full},
	}
}

type rpcStatus struct {
	Code    int          `json:"code"`
	Message string       `json:"message"`
	Status  string       `json:"status"`
	Details []*errorInfo `json:"details,omitzero"`
}

type errorInfo struct {
	Type     string            `json:"@type"`
	Reason   string            `json:"reason"`
	Domain   string            `json:"domain"`
	Metadata map[string]string `json:"metadata,omitzero"`
}

func writeError(w http.ResponseWriter, e *apiError) {
	var details []*errorInfo
	if e.Reason != "" {
		details = []*errorInfo{{Type: "type.googleapis.com/google.rpc.ErrorInfo", Reason: e.Reason, Domain: e.Domain, Metadata: e.Metadata}}
	}
	writeJSON(w, e.Status, struct {
		Error rpcStatus `json:"error"`
	}{rpcStatus{Code: e.Status, Message: e.Message, Status: rpccode.Of(e.Status, e.code).String(), Details: details}})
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
