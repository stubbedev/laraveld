package mcptool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	toon "github.com/toon-format/toon-go"
)

// encode serializes value. TOON is the default; a value it cannot encode is
// written as JSON.
func encode(value any, format Format) string {
	if format == JSON {
		return marshalIndent(value)
	}

	tree, err := toonTree(value)
	if err != nil {
		return marshalIndent(value)
	}

	out, err := toon.MarshalString(tree)
	if err != nil {
		return marshalIndent(value)
	}

	return out
}

// errNonStringKey would mean encoding/json emitted an object key that is not a
// string; encode then falls back to JSON.
var errNonStringKey = errors.New("toon: non-string object key")

// toonTree rebuilds value from its JSON encoding for the TOON encoder, which
// only reads `toon` struct tags. Going through encoding/json gives both formats
// the same field names and omitempty rules, and objects become toon.Object so
// struct field order survives.
func toonTree(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("toon: encode json: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	return readJSONValue(dec)
}

func readJSONValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("toon: read json: %w", err)
	}

	switch typed := tok.(type) {
	case json.Delim:
		if typed == '[' {
			return readJSONArray(dec)
		}

		return readJSONObject(dec)
	case json.Number:
		return readJSONNumber(typed)
	default: // string, bool, nil
		return typed, nil
	}
}

// readJSONArray reads the elements after an opening '[' through its ']'.
func readJSONArray(dec *json.Decoder) (any, error) {
	arr := []any{}

	for dec.More() {
		elem, err := readJSONValue(dec)
		if err != nil {
			return nil, err
		}

		arr = append(arr, elem)
	}

	_, err := dec.Token() // ]
	if err != nil {
		return nil, fmt.Errorf("toon: read json: %w", err)
	}

	return arr, nil
}

// readJSONObject reads the members after an opening '{' through its '}',
// keeping their order.
func readJSONObject(dec *json.Decoder) (any, error) {
	var obj toon.Object

	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("toon: read json: %w", err)
		}

		key, ok := keyTok.(string) // object keys are always strings
		if !ok {
			return nil, errNonStringKey
		}

		elem, err := readJSONValue(dec)
		if err != nil {
			return nil, err
		}

		obj.Fields = append(obj.Fields, toon.Field{Key: key, Value: elem})
	}

	_, err := dec.Token() // }
	if err != nil {
		return nil, fmt.Errorf("toon: read json: %w", err)
	}

	return obj, nil
}

// readJSONNumber keeps integers integral; anything else becomes a float.
func readJSONNumber(num json.Number) (any, error) {
	whole, err := num.Int64()
	if err == nil {
		return whole, nil
	}

	frac, err := num.Float64()
	if err != nil {
		return nil, fmt.Errorf("toon: read json number: %w", err)
	}

	return frac, nil
}

func marshalIndent(value any) string {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")

	err := enc.Encode(value)
	if err != nil {
		return ""
	}

	return strings.TrimRight(buf.String(), "\n")
}
