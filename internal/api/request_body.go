package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
)

var (
	errRequestBodyTooLarge = errors.New("request body too large")
	errRequestBodyInvalid  = errors.New("request body is not one strict JSON object")
)

// bodyRules selects what a route accepts beyond the common rules.
type bodyRules struct {
	// allowEmpty accepts an empty (or whitespace-only) body and leaves the
	// target unchanged.
	allowEmpty bool
	// rejectNull refuses an explicit null for any field. A null would leave a
	// field at its previous value, so it cannot express a decision.
	rejectNull bool
}

// decodeRequestBody reads the complete body, bounded by limit, before parsing
// anything, and decodes exactly one JSON object into target. It refuses
// trailing data, duplicate keys (including keys equal under encoding/json's
// case folding), names that are not the exact JSON name of a target field, and
// type mismatches. Nothing is decoded into target unless every rule holds.
// The returned error never contains request content.
func decodeRequestBody(writer http.ResponseWriter, request *http.Request, limit int64, target any, rules bodyRules) error {
	var body []byte
	if request.Body != nil {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(writer, request.Body, limit))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return errRequestBodyTooLarge
			}
			return errRequestBodyInvalid
		}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		if rules.allowEmpty {
			return nil
		}
		return errRequestBodyInvalid
	}
	if trimmed[0] != '{' || jsonstrict.Check(trimmed) != nil {
		return errRequestBodyInvalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(trimmed, &fields) != nil {
		return errRequestBodyInvalid
	}
	allowed := jsonFieldNames(target)
	for name, value := range fields {
		if _, ok := allowed[name]; !ok {
			return errRequestBodyInvalid
		}
		if rules.rejectNull && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errRequestBodyInvalid
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	scratch := reflect.New(reflect.TypeOf(target).Elem())
	if decoder.Decode(scratch.Interface()) != nil {
		return errRequestBodyInvalid
	}
	reflect.ValueOf(target).Elem().Set(scratch.Elem())
	return nil
}

// writeBodyError answers a refused body: 413 for an oversized one, otherwise
// 400 with the route's fixed message.
func writeBodyError(writer http.ResponseWriter, err error, message string) {
	if errors.Is(err, errRequestBodyTooLarge) {
		writeJSON(writer, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
		return
	}
	writeJSON(writer, http.StatusBadRequest, map[string]string{"error": message})
}

// jsonFieldNames returns the exact JSON names of target's (a pointer to a
// struct) exported fields.
func jsonFieldNames(target any) map[string]struct{} {
	names := map[string]struct{}{}
	kind := reflect.TypeOf(target).Elem()
	for i := 0; i < kind.NumField(); i++ {
		field := kind.Field(i)
		if !field.IsExported() {
			continue
		}
		name := field.Name
		if tag, ok := field.Tag.Lookup("json"); ok {
			tagName, _, _ := strings.Cut(tag, ",")
			if tagName == "-" {
				continue
			}
			if tagName != "" {
				name = tagName
			}
		}
		names[name] = struct{}{}
	}
	return names
}
