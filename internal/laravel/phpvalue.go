package laravel

import (
	"fmt"

	"github.com/stubbedev/phpkit/consteval"
)

const phpArrayString = "Array"

func configIndexRule() consteval.IndexRule { return consteval.IndexRuleFor(projectPHP) }

func lookup(value consteval.Value, key string) (consteval.Value, bool) {
	if found, isSet := value.Lookup(key); isSet {
		return found, true
	}

	if value.Complete() {
		return consteval.Value{}, false
	}

	return consteval.UnknownValue(), false
}

func emptyArray() consteval.Value {
	array := consteval.NewArrayBuilder(0, configIndexRule())

	return array.Value()
}

func withItem(target consteval.Value, key string, value consteval.Value) consteval.Value {
	array := consteval.NewArrayBuilderFrom(target, configIndexRule())
	array.Set(consteval.StringValue(key), value)

	return array.Value()
}

func mergedArrays(base, over consteval.Value) consteval.Value {
	if base.Kind() != consteval.Array || over.Kind() != consteval.Array {
		return consteval.UnknownValue()
	}

	array := consteval.NewArrayBuilder(base.Items().Len()+over.Items().Len(), configIndexRule())
	array.Merge(base)
	array.Merge(over)

	return array.Value()
}

func export(value consteval.Value) (any, bool) {
	switch value.Kind() {
	case consteval.Null:
		return nil, false
	case consteval.Bool:
		b, _ := value.Bool()

		return b, false
	case consteval.Int:
		n, _ := value.Int()

		return n, false
	case consteval.Float:
		f, _ := value.Float()

		return f, false
	case consteval.String:
		text, _ := value.Text()

		return text, false
	case consteval.Array:
		return exportItems(value.Items(), value.Complete())
	case consteval.Path, consteval.ThisFile, consteval.Composite, consteval.Unknown:
		return nil, true
	}

	return nil, true
}

func exportItems(items consteval.Items, certain bool) (any, bool) {
	lossy := !certain

	if isList(items) {
		out := make([]any, items.Len())

		for i, item := range items.All() {
			var itemLossy bool

			out[i], itemLossy = export(item.Value)
			lossy = lossy || itemLossy
		}

		return out, lossy
	}

	out := make(map[string]any, items.Len())

	for _, item := range items.All() {
		key, known := item.Key.StringCast()
		if !known {
			continue
		}

		value, itemLossy := export(item.Value)
		out[key] = value
		lossy = lossy || itemLossy
	}

	return out, lossy
}

func isList(items consteval.Items) bool {
	for i, item := range items.All() {
		if num, isInt := item.Key.Int(); !isInt || num != int64(i) {
			return false
		}
	}

	return true
}

// PHPString converts a value the way PHP's string conversion does: null and
// false are "", true is "1", floats as PHP prints them, arrays are "Array".
func PHPString(val any) string {
	if scalar, isScalar := scalarValue(val); isScalar {
		text, _ := scalar.StringCast()

		return text
	}

	switch val.(type) {
	case []any, map[string]any:
		return phpArrayString
	default:
		return fmt.Sprint(val)
	}
}

// PHPTruthy reports PHP truthiness: null, false, 0, 0.0, "", "0" and empty
// arrays are false; everything else is true.
func PHPTruthy(val any) bool {
	if scalar, isScalar := scalarValue(val); isScalar {
		truth, _ := scalar.BoolCast()

		return truth
	}

	switch typed := val.(type) {
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return true
	}
}

func scalarValue(val any) (consteval.Value, bool) {
	switch typed := val.(type) {
	case nil:
		return consteval.Value{}, true
	case bool:
		return consteval.BoolValue(typed), true
	case string:
		return consteval.StringValue(typed), true
	case int64:
		return consteval.IntValue(typed), true
	case float64:
		return consteval.FloatValue(typed), true
	default:
		return consteval.Value{}, false
	}
}
