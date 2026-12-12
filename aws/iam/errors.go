package iam

import (
	"cmp"
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"

	"github.com/parallelworks/squall/fault"
)

type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message) }

func newError(status int, code, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalidInput(format string, args ...any) *apiError {
	return newError(http.StatusBadRequest, "InvalidInput", format, args...)
}

func unsupported(action, param string) *apiError {
	return invalidInput("squall: %s does not support the parameter %s", action, param)
}

func noSuchRole(name string) *apiError {
	return newError(http.StatusNotFound, "NoSuchEntity", "The role with name %s cannot be found.", name)
}

func notAttachable(arn string) *apiError {
	return newError(http.StatusNotFound, "NoSuchEntity", "Policy %s does not exist or is not attachable.", arn)
}

func invalidARN(arn string) *apiError {
	return invalidInput("ARN %s is not valid.", arn)
}

func limitExceeded(quota string, limit int) *apiError {
	return newError(http.StatusConflict, "LimitExceeded", "Cannot exceed quota for %s: %d", quota, limit)
}

func duplicateTags() *apiError {
	return invalidInput("Duplicate tag keys found. Please note that Tag keys are case insensitive.")
}

func malformedPolicy(message string) *apiError {
	return newError(http.StatusBadRequest, "MalformedPolicyDocument", "%s", message)
}

// violations collects constraint violations, reported together in the
// "N validation errors detected" form IAM answers with ValidationError.
type violations []string

func (v *violations) add(format string, args ...any) { *v = append(*v, fmt.Sprintf(format, args...)) }

func (v violations) err() *apiError {
	if len(v) == 0 {
		return nil
	}
	noun := "errors"
	if len(v) == 1 {
		noun = "error"
	}
	return newError(http.StatusBadRequest, "ValidationError", "%d validation %s detected: %s", len(v), noun, strings.Join(v, "; "))
}

// faultError maps the fault package's generic reasons to IAM's codes; any other reason is the code itself.
func faultError(f fault.Fault) *apiError {
	status := cmp.Or(f.Status, http.StatusServiceUnavailable)
	code := f.Reason
	switch code {
	case "", "backendError":
		code = "ServiceFailure"
		if status == http.StatusServiceUnavailable {
			code = "ServiceUnavailable"
		}
	case "rateLimitExceeded":
		code, status = "Throttling", http.StatusBadRequest
	}
	return &apiError{Status: status, Code: code, Message: f.ErrorMessage()}
}

type errorResponse struct {
	XMLName   xml.Name `xml:"ErrorResponse"`
	NS        string   `xml:"xmlns,attr"`
	Error     errorXML `xml:"Error"`
	RequestID string   `xml:"RequestId"`
}

type errorXML struct {
	Type    string `xml:"Type"`
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func writeError(w http.ResponseWriter, requestID string, e *apiError) {
	kind := "Sender"
	if e.Status >= http.StatusInternalServerError {
		kind = "Receiver"
	}
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(e.Status)
	_, _ = w.Write([]byte(xml.Header))
	// The status is already sent, so a client that went away is all an error here can mean.
	_ = xml.NewEncoder(w).Encode(errorResponse{NS: namespace, Error: errorXML{Type: kind, Code: e.Code, Message: e.Message}, RequestID: requestID})
}

type responseMetadata struct {
	RequestID string `xml:"RequestId"`
}

// writeResult answers action with result, which is nil for an action that
// returns nothing, in the awsQuery envelope.
func writeResult(w http.ResponseWriter, action, requestID string, result any) {
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(xml.Header))
	enc := xml.NewEncoder(w)
	start := xml.StartElement{Name: xml.Name{Local: action + "Response"}, Attr: []xml.Attr{{Name: xml.Name{Local: "xmlns"}, Value: namespace}}}
	_ = enc.EncodeToken(start)
	if result != nil {
		_ = enc.EncodeElement(result, xml.StartElement{Name: xml.Name{Local: action + "Result"}})
	}
	_ = enc.EncodeElement(responseMetadata{RequestID: requestID}, xml.StartElement{Name: xml.Name{Local: "ResponseMetadata"}})
	_ = enc.EncodeToken(start.End())
	_ = enc.Flush()
}
