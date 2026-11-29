package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
)

var (
	errEmptyBody   = errors.New("request body is empty")
	errInvalidBody = errors.New("request body is not a single valid JSON object for this endpoint")
)

// decodeJSONBody strictly decodes one JSON object into dst, a pointer to a
// struct of flat fields:
//   - the body is capped at maxBytes,
//   - it must be exactly one JSON object, with nothing but whitespace after it,
//   - every key must match a field's json name exactly (case-sensitive), and
//     no key may appear twice.
//
// The last rule closes a request-smuggling gap in encoding/json, which
// matches keys case-insensitively and lets the last duplicate win: a proxy,
// WAF or log that reads the first "amount" would see a different payment
// from the one the API executes ({"amount":"1.00","amount":"900.00"}).
//
// An empty body returns errEmptyBody, which callers may accept or reject.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
	if err != nil {
		return errInvalidBody // includes "too large"
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return errEmptyBody
	}
	if err := checkObjectKeys(raw, allowedKeys(dst)); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return errInvalidBody
	}
	return nil
}

// checkObjectKeys walks the top-level object: its keys must be in allowed,
// unique and exactly spelled, and only whitespace may follow it.
func checkObjectKeys(raw []byte, allowed map[string]bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errInvalidBody
	}
	seen := make(map[string]bool, len(allowed))
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return errInvalidBody
		}
		key, ok := tok.(string)
		if !ok || !allowed[key] || seen[key] {
			return errInvalidBody
		}
		seen[key] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return errInvalidBody
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return errInvalidBody
	}
	// Anything after the object other than whitespace, including a stray
	// "}" or "]" that dec.More() does not report, is rejected.
	if len(bytes.TrimSpace(raw[dec.InputOffset():])) != 0 {
		return errInvalidBody
	}
	return nil
}

// allowedKeys returns the exact json names of dst's struct fields.
func allowedKeys(dst any) map[string]bool {
	t := reflect.TypeOf(dst)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	keys := make(map[string]bool, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch name {
		case "-":
			continue
		case "":
			name = f.Name
		}
		keys[name] = true
	}
	return keys
}
