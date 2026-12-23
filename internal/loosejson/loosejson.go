// Package loosejson reads JSON whose shape the writer does not promise:
// decoded values are asked for as a type, and are empty when they are another.
package loosejson

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Float reads a number that may arrive as a JSON number or, as Telescope
// writes query times (number_format), a numeric string.
func Float(value any) float64 {
	switch num := value.(type) {
	case float64:
		return num
	case int:
		return float64(num)
	case int64:
		return float64(num)
	case json.Number:
		f, _ := num.Float64()

		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(num), 64)

		return f
	}

	return 0
}

// List is value when it is an array.
func List(value any) []any {
	if arr, ok := value.([]any); ok {
		return arr
	}

	return nil
}

// Map is value when it is an object.
func Map(value any) map[string]any {
	if obj, ok := value.(map[string]any); ok {
		return obj
	}

	return nil
}

// Decode parses raw as JSON when it looks like JSON, else returns it as is.
func Decode(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return raw
	}

	var parsed any

	err := json.Unmarshal([]byte(trimmed), &parsed)
	if err == nil {
		return parsed
	}

	return raw
}
