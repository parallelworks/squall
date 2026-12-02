package network

import (
	"cmp"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/parallelworks/squall/fault"
	osapi "github.com/parallelworks/squall/internal/openstack"
)

type apiError struct {
	Status  int
	Type    string
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Type, e.Message) }

func badRequest(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Type: "HTTPBadRequest", Message: fmt.Sprintf(format, args...)}
}

func invalidInput(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Type: "InvalidInput", Message: "Invalid input for operation: " + fmt.Sprintf(format, args...)}
}

func notFound(kind, id string) *apiError {
	return &apiError{Status: http.StatusNotFound, Type: kind + "NotFound", Message: fmt.Sprintf("%s %s could not be found.", label(kind), id)}
}

func conflict(typ, format string, args ...any) *apiError {
	return &apiError{Status: http.StatusConflict, Type: typ, Message: fmt.Sprintf(format, args...)}
}

func overQuota(resource string) *apiError {
	return conflict("OverQuota", "Quota exceeded for resources: ['%s'].", resource)
}

func policyDenied(missing []string) *apiError {
	rule, _, _ := strings.Cut(missing[0], "|")
	return &apiError{Status: http.StatusForbidden, Type: "PolicyNotAuthorized", Message: fmt.Sprintf("(rule:%s) is disallowed by policy", rule)}
}

func unimplemented(r *http.Request) *apiError {
	return &apiError{Status: http.StatusNotFound, Type: "HTTPNotFound", Message: "squall: " + r.Method + " " + r.URL.Path + " is not implemented"}
}

func faultError(f fault.Fault) *apiError {
	typ := "ServiceUnavailable"
	if f.Reason != "" {
		r, n := utf8.DecodeRuneInString(f.Reason)
		typ = string(unicode.ToUpper(r)) + f.Reason[n:]
	}
	return &apiError{Status: cmp.Or(f.Status, http.StatusServiceUnavailable), Type: typ, Message: f.ErrorMessage()}
}

// label spells a resource kind as Neutron's messages do.
func label(kind string) string {
	switch kind {
	case "FloatingIP":
		return "Floating IP"
	default:
		return kind
	}
}

func writeError(w http.ResponseWriter, e *apiError) {
	if e.Status == http.StatusUnauthorized {
		osapi.WriteJSON(w, e.Status, map[string]any{"error": map[string]any{
			"code": e.Status, "title": http.StatusText(e.Status), "message": e.Message,
		}})
		return
	}
	osapi.WriteJSON(w, e.Status, map[string]any{"NeutronError": map[string]string{
		"type": e.Type, "message": e.Message, "detail": "",
	}})
}

func unauthorized() *apiError {
	return &apiError{Status: http.StatusUnauthorized, Message: "The request you have made requires authentication."}
}
