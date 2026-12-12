package fsx

import (
	"cmp"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/parallelworks/squall/fault"
)

type apiError struct {
	Status  int
	Code    string
	Message string
	// Parameter and ResourceARN are members some of FSx's error types carry.
	Parameter   string
	ResourceARN string
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message) }

func clientError(code, format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Code: code, Message: fmt.Sprintf(format, args...)}
}

func badRequest(format string, args ...any) *apiError {
	return clientError("BadRequest", format, args...)
}

func serializationError(format string, args ...any) *apiError {
	return clientError("SerializationException", format, args...)
}

func unknownOperation(what string) *apiError {
	return &apiError{Status: http.StatusNotFound, Code: "UnknownOperationException", Message: "squall: " + strings.TrimSpace(what) + " is not implemented"}
}

func fileSystemNotFound(id string) *apiError {
	return clientError("FileSystemNotFound", "File system '%s' does not exist.", id)
}

func incompatibleParameter(parameter, format string, args ...any) *apiError {
	e := clientError("IncompatibleParameterError", format, args...)
	e.Parameter = parameter
	return e
}

func resourceNotFound(arn string) *apiError {
	e := clientError("ResourceNotFound", "Resource %s does not exist.", arn)
	e.ResourceARN = arn
	return e
}

func notServiceResource(arn string) *apiError {
	e := clientError("NotServiceResourceError", "Resource %s is not an Amazon FSx resource.", arn)
	e.ResourceARN = arn
	return e
}

// faultError maps the fault package's generic reasons to the API's codes; any other reason is the code itself.
func faultError(f fault.Fault) *apiError {
	status := cmp.Or(f.Status, http.StatusServiceUnavailable)
	code := f.Reason
	switch code {
	case "", "backendError":
		code = "InternalServerError"
		if status == http.StatusServiceUnavailable {
			code = "ServiceUnavailable"
		}
	case "rateLimitExceeded":
		code, status = "ThrottlingException", http.StatusBadRequest
	}
	return &apiError{Status: status, Code: code, Message: f.ErrorMessage()}
}

type errorJSON struct {
	Type        string `json:"__type"`
	Message     string `json:"Message"`
	Parameter   string `json:"Parameter,omitempty"`
	ResourceARN string `json:"ResourceARN,omitempty"`
}

func writeError(w http.ResponseWriter, e *apiError) {
	w.Header().Set("X-Amzn-ErrorType", e.Code)
	writeJSON(w, e.Status, errorJSON{Type: e.Code, Message: e.Message, Parameter: e.Parameter, ResourceARN: e.ResourceARN})
}

// violations collects constraint violations in the form AWS services report them.
type violations []string

func (v *violations) add(shown, path, constraint string) {
	*v = append(*v, fmt.Sprintf("Value %s at '%s' failed to satisfy constraint: Member must %s", shown, path, constraint))
}

func (v *violations) null(path string) { v.add("null", path, "not be null") }

// str checks a string member's length and pattern; re may be nil.
func (v *violations) str(value *string, path string, minLen, maxLen int, pattern string, re *regexp.Regexp) {
	if value == nil {
		return
	}
	shown := "'" + *value + "'"
	switch n := utf8.RuneCountInString(*value); {
	case n < minLen:
		v.add(shown, path, fmt.Sprintf("have length greater than or equal to %d", minLen))
	case n > maxLen:
		v.add(shown, path, fmt.Sprintf("have length less than or equal to %d", maxLen))
	}
	if re != nil && !re.MatchString(*value) {
		v.add(shown, path, "satisfy regular expression pattern: "+pattern)
	}
}

func (v *violations) enum(value *string, path string, allowed []string) {
	if value != nil && !slices.Contains(allowed, *value) {
		v.add("'"+*value+"'", path, "satisfy enum value set: ["+strings.Join(allowed, ", ")+"]")
	}
}

func (v *violations) between(value *int32, path string, lo, hi int32) {
	switch {
	case value == nil:
	case *value < lo:
		v.add(fmt.Sprintf("'%d'", *value), path, fmt.Sprintf("have value greater than or equal to %d", lo))
	case *value > hi:
		v.add(fmt.Sprintf("'%d'", *value), path, fmt.Sprintf("have value less than or equal to %d", hi))
	}
}

// count checks the number of members of a list, which in every operation modeled holds at most 50.
func (v *violations) count(values []string, path string, lo int) {
	const hi = 50
	shown := "'[" + strings.Join(values, ", ") + "]'"
	switch {
	case values == nil:
	case len(values) < lo:
		v.add(shown, path, fmt.Sprintf("have length greater than or equal to %d", lo))
	case len(values) > hi:
		v.add(shown, path, fmt.Sprintf("have length less than or equal to %d", hi))
	}
}

// err joins the violations in the "N validation errors detected" form, or is nil without any.
func (v violations) err() *apiError {
	if len(v) == 0 {
		return nil
	}
	noun := "errors"
	if len(v) == 1 {
		noun = "error"
	}
	return clientError("ValidationException", "%d validation %s detected: %s", len(v), noun, strings.Join(v, "; "))
}
