package identity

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

func invalid(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

func unauthorized() *apiError {
	return &apiError{Status: http.StatusUnauthorized, Message: "The request you have made requires authentication."}
}

func notFound(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusNotFound, Message: fmt.Sprintf(format, args...)}
}

func forbidden(missing []string) *apiError {
	rule, _, _ := strings.Cut(missing[0], "|")
	return &apiError{Status: http.StatusForbidden, Message: "You are not authorized to perform the requested action: " + rule + "."}
}

func unimplemented(r *http.Request) *apiError {
	return notFound("squall: %s %s is not implemented", r.Method, r.URL.Path)
}

func faultError(f fault.Fault) *apiError {
	return &apiError{Status: cmp.Or(f.Status, http.StatusServiceUnavailable), Message: f.ErrorMessage()}
}

func writeError(w http.ResponseWriter, r *http.Request, e *apiError) {
	if e.Status == http.StatusUnauthorized {
		w.Header().Set("Www-Authenticate", fmt.Sprintf("Keystone uri=%q", osapi.Origin(r)+"/v3"))
	}
	type body struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Title   string `json:"title"`
	}
	osapi.WriteJSON(w, e.Status, struct {
		Error body `json:"error"`
	}{body{e.Status, e.Message, http.StatusText(e.Status)}})
}
