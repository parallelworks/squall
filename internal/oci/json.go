package oci

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"
)

// Decode reads body, a JSON object, into v. A field v has no place for
// answers 400 InvalidParameter, as does a value of the wrong type; a body
// that is not JSON answers 400 CannotParseRequest.
func Decode(body []byte, v any) *Error {
	if len(bytes.TrimSpace(body)) == 0 {
		return CannotParseRequest("The request body is missing.")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var syntax *json.SyntaxError
		var typ *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syntax), errors.Is(err, io.ErrUnexpectedEOF):
			return CannotParseRequest("The request body is not valid JSON: %v", err)
		case errors.As(err, &typ):
			return InvalidParameter("%s must be %s, not %s.", typ.Field, typ.Type, typ.Value)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return InvalidParameter("squall: the field %s is not supported.", strings.TrimPrefix(err.Error(), "json: unknown field "))
		}
		return InvalidParameter("%v", err)
	}
	if dec.More() {
		return CannotParseRequest("The request body holds more than one JSON value.")
	}
	return nil
}

// WriteJSON answers with body as JSON.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		panic("squall: encoding a response: " + err.Error())
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Once the status is sent, a client that went away is all a write error can mean.
	_, _ = w.Write(b)
}

// Stamp is t as OCI shows times, in UTC to the millisecond.
func Stamp(t time.Time) time.Time {
	return t.UTC().Truncate(time.Millisecond)
}

// DefinedTags are a resource's defined tags, by namespace and key.
type DefinedTags = map[string]map[string]any

// CloneDefined returns a deep copy of d, never nil.
func CloneDefined(d DefinedTags) DefinedTags {
	out := make(DefinedTags, len(d))
	for ns, kv := range d {
		out[ns] = maps.Clone(kv)
		if out[ns] == nil {
			out[ns] = map[string]any{}
		}
	}
	return out
}

// CloneFreeform returns a copy of f, never nil.
func CloneFreeform(f map[string]string) map[string]string {
	out := maps.Clone(f)
	if out == nil {
		out = map[string]string{}
	}
	return out
}
