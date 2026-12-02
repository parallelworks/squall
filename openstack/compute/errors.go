package compute

import (
	"cmp"
	"fmt"
	"net/http"
	"strings"

	"github.com/parallelworks/squall/fault"
	osapi "github.com/parallelworks/squall/internal/openstack"
)

type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Message) }

func badRequest(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

func schemaError(field, format string, args ...any) *apiError {
	return badRequest("Invalid input for field/attribute %s. %s", field, fmt.Sprintf(format, args...))
}

func forbidden(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusForbidden, Message: fmt.Sprintf(format, args...)}
}

func notFound(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusNotFound, Message: fmt.Sprintf(format, args...)}
}

func conflict(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusConflict, Message: fmt.Sprintf(format, args...)}
}

func instanceNotFound(id string) *apiError {
	return notFound("Instance %s could not be found.", id)
}

func policyDenied(missing []string) *apiError {
	rule, _, _ := strings.Cut(missing[0], "|")
	return forbidden("Policy doesn't allow %s to be performed.", rule)
}

func unimplemented(r *http.Request) *apiError {
	return notFound("squall: %s %s is not implemented", r.Method, r.URL.Path)
}

func faultError(f fault.Fault) *apiError {
	return &apiError{Status: cmp.Or(f.Status, http.StatusServiceUnavailable), Message: f.ErrorMessage()}
}

// faultNames are the keys Nova wraps an error of each status in.
var faultNames = map[int]string{
	http.StatusBadRequest:            "badRequest",
	http.StatusUnauthorized:          "unauthorized",
	http.StatusForbidden:             "forbidden",
	http.StatusNotFound:              "itemNotFound",
	http.StatusMethodNotAllowed:      "badMethod",
	http.StatusConflict:              "conflictingRequest",
	http.StatusRequestEntityTooLarge: "overLimit",
	http.StatusUnsupportedMediaType:  "badMediaType",
	http.StatusTooManyRequests:       "overLimit",
	http.StatusNotImplemented:        "notImplemented",
	http.StatusServiceUnavailable:    "serviceUnavailable",
}

func unauthorized() *apiError {
	return &apiError{Status: http.StatusUnauthorized, Message: "The request you have made requires authentication."}
}

func writeError(w http.ResponseWriter, e *apiError) {
	if e.Status == http.StatusUnauthorized {
		osapi.WriteJSON(w, e.Status, map[string]any{"error": map[string]any{
			"code": e.Status, "title": http.StatusText(e.Status), "message": e.Message,
		}})
		return
	}
	name := cmp.Or(faultNames[e.Status], "computeFault")
	osapi.WriteJSON(w, e.Status, map[string]any{name: map[string]any{"code": e.Status, "message": e.Message}})
}
