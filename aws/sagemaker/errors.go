package sagemaker

import (
	"cmp"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/squall/fault"
)

type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message) }

func clientError(code, format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Code: code, Message: fmt.Sprintf(format, args...)}
}

func validationError(format string, args ...any) *apiError {
	return clientError("ValidationException", format, args...)
}

func serializationError(format string, args ...any) *apiError {
	return clientError("SerializationException", format, args...)
}

func notFound(format string, args ...any) *apiError {
	return clientError("ResourceNotFound", format, args...)
}

func inUse(format string, args ...any) *apiError {
	return clientError("ResourceInUse", format, args...)
}

func unknownOperation(what string) *apiError {
	return &apiError{Status: http.StatusNotFound, Code: "UnknownOperationException", Message: "squall: " + strings.TrimSpace(what) + " is not implemented"}
}

func limitExceeded(quota, unit string, limit, used int) *apiError {
	return clientError("ResourceLimitExceeded",
		"The account-level service limit '%s' is %d %s, with current utilization of %d %s and a request delta of 1 %s. "+
			"Please use AWS Service Quotas to request an increase for this quota. "+
			"If AWS Service Quotas is not available, contact AWS support to request an increase for this quota.",
		quota, limit, unit, used, unit, unit)
}

// faultError maps the fault package's generic reasons to the API's codes; any other reason is the code itself.
func faultError(f fault.Fault) *apiError {
	status := cmp.Or(f.Status, http.StatusServiceUnavailable)
	code := f.Reason
	switch code {
	case "", "backendError":
		code = "InternalFailure"
		if status == http.StatusServiceUnavailable {
			code = "ServiceUnavailable"
		}
	case "rateLimitExceeded":
		code, status = "ThrottlingException", http.StatusBadRequest
	}
	return &apiError{Status: status, Code: code, Message: f.ErrorMessage()}
}

type errorJSON struct {
	Type    string `json:"__type"`
	Message string `json:"Message"`
}

func writeError(w http.ResponseWriter, e *apiError) {
	w.Header().Set("X-Amzn-ErrorType", e.Code)
	writeJSON(w, e.Status, errorJSON{Type: e.Code, Message: e.Message})
}

// violations collects constraint violations in the "N validation errors detected" form AWS services use.
type violations []string

func (v *violations) add(value *string, path, constraint string) {
	shown := "null"
	if value != nil {
		shown = "'" + *value + "'"
	}
	*v = append(*v, fmt.Sprintf("Value %s at '%s' failed to satisfy constraint: Member must %s", shown, path, constraint))
}

// str checks a string against the API reference's length and pattern; a nil one passes unless required.
func (v *violations) str(value *string, path string, f format, required bool) {
	if value == nil {
		if required {
			v.add(nil, path, "not be null")
		}
		return
	}
	switch {
	case len(*value) > f.max:
		v.add(value, path, fmt.Sprintf("have length less than or equal to %d", f.max))
	case len(*value) < f.min:
		v.add(value, path, fmt.Sprintf("have length greater than or equal to %d", f.min))
	}
	if f.re != nil && !f.re.MatchString(*value) {
		v.add(value, path, "satisfy regular expression pattern: "+f.pattern)
	}
}

func (v *violations) enum(value *string, path string, allowed []string, required bool) {
	if value == nil {
		if required {
			v.add(nil, path, "not be null")
		}
		return
	}
	if !slices.Contains(allowed, *value) {
		v.add(value, path, "satisfy enum value set: ["+strings.Join(allowed, ", ")+"]")
	}
}

func (v *violations) list(values []string, path string, f format, minItems, maxItems int) {
	if values == nil {
		return
	}
	if len(values) < minItems || len(values) > maxItems {
		*v = append(*v, fmt.Sprintf("Value '[%s]' at '%s' failed to satisfy constraint: Member must have length between %d and %d",
			strings.Join(values, ", "), path, minItems, maxItems))
	}
	for i := range values {
		v.str(&values[i], fmt.Sprintf("%s.%d.member", path, i+1), f, true)
	}
}

func (v *violations) between(value *int32, path string, lo, hi int32) {
	if value == nil {
		return
	}
	shown := strconv.Itoa(int(*value))
	switch {
	case *value < lo:
		v.add(&shown, path, fmt.Sprintf("have value greater than or equal to %d", lo))
	case *value > hi:
		v.add(&shown, path, fmt.Sprintf("have value less than or equal to %d", hi))
	}
}

func (v violations) err() *apiError {
	if len(v) == 0 {
		return nil
	}
	noun := "errors"
	if len(v) == 1 {
		noun = "error"
	}
	return validationError("%d validation %s detected: %s", len(v), noun, strings.Join(v, "; "))
}

// format is a string member's constraints in the API reference.
type format struct {
	pattern  string
	re       *regexp.Regexp
	min, max int
}

func pattern(p string, minLen, maxLen int) format {
	f := format{pattern: p, min: minLen, max: maxLen}
	if p != "" {
		f.re = regexp.MustCompile(`^(?:` + p + `)$`)
	}
	return f
}

var (
	nameFormat         = pattern(`[a-zA-Z0-9](-*[a-zA-Z0-9]){0,62}`, 0, 63)
	domainIDFormat     = pattern(`d-(-*[a-z0-9]){1,61}`, 0, 63)
	roleFormat         = pattern(`arn:aws[a-z\-]*:iam::\d{12}:role/?[a-zA-Z_0-9+=,.@\-_/]+`, 20, 2048)
	networkIDFormat    = pattern(`[-0-9a-zA-Z]+`, 0, 32)
	kmsKeyFormat       = pattern(`[a-zA-Z0-9:/_-]*`, 0, 2048)
	tagKeyFormat       = pattern(`([\p{L}\p{Z}\p{N}_.:/=+\-@]*)`, 1, 128)
	tagValueFormat     = pattern(`([\p{L}\p{Z}\p{N}_.:/=+\-@]*)`, 0, 256)
	arnFormat          = pattern(`arn:aws[a-z-]*:sagemaker:[a-z0-9-]*:[0-9]{12}:.+`, 0, 256)
	tokenFormat        = pattern(``, 0, 8192)
	featureGroupFormat = pattern(`[a-zA-Z0-9]([_-]*[a-zA-Z0-9]){0,63}`, 1, 64)
	containsFormat     = pattern(`[a-zA-Z0-9-]+`, 0, 63)
	landingURIFormat   = pattern(``, 0, 1023)
)
