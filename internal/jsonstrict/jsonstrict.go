// Package jsonstrict checks what encoding/json silently forgives. A reply that
// is evidence of an external effect must be exactly one well-formed JSON value
// whose objects carry no duplicate keys: encoding/json keeps the last of two
// equal keys, and it matches struct fields case-insensitively, so a reply can
// otherwise name one identity and be read as another. Keys that differ only by
// case or Unicode folding therefore count as duplicates, except inside the free-form maps
// Kubernetes defines as case sensitive (labels, annotations).
package jsonstrict

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// ErrDuplicateKey reports an object with a repeated key.
var ErrDuplicateKey = errors.New("JSON object has a duplicate key")

// Check returns an error unless data is exactly one JSON value without
// duplicate object keys at any depth.
func Check(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := walk(decoder, false); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("JSON has trailing data")
	}
	return nil
}

// walk consumes one value. caseSensitive is true for the direct children of a
// free-form map, whose keys are compared exactly.
func walk(decoder *json.Decoder, caseSensitive bool) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, isString := keyToken.(string)
			if !isString {
				return errors.New("JSON object key is not a string")
			}
			folded := key
			if !caseSensitive {
				folded = foldName(key)
			}
			if _, duplicate := seen[folded]; duplicate {
				return fmt.Errorf("%w: %q", ErrDuplicateKey, key)
			}
			seen[folded] = struct{}{}
			if err := walk(decoder, foldName(key) == "LABELS" || foldName(key) == "ANNOTATIONS"); err != nil {
				return err
			}
		}
		_, err := decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := walk(decoder, false); err != nil {
				return err
			}
		}
		_, err := decoder.Token()
		return err
	}
	return nil
}

// foldName uses the smallest member of each Unicode SimpleFold cycle, the
// same equivalence encoding/json uses to match names to struct fields. Lower-
// or uppercase conversion alone misses cycles such as S/s/ſ and K/k/K.
func foldName(name string) string {
	return strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, name)
}
