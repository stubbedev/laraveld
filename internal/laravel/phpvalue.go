package laravel

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/stubbedev/phpkit/consteval"
)

type arrayKey struct {
	str   string
	num   int64
	isInt bool
}

func intKey(num int64) arrayKey { return arrayKey{str: "", num: num, isInt: true} }

func stringKey(str string) arrayKey {
	if !canonicalInteger.MatchString(str) {
		return arrayKey{str: str, num: 0, isInt: false}
	}

	num, err := strconv.ParseInt(str, 10, 64)
	if err != nil {
		return arrayKey{str: str, num: 0, isInt: false}
	}

	return intKey(num)
}

var canonicalInteger = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)

// String is the key as PHP casts it to a string.
func (k arrayKey) String() string {
	if k.isInt {
		return strconv.FormatInt(k.num, 10)
	}

	return k.str
}

// configValue is a config value: as a PHP file evaluates it, or an array a
// merge of config arrays built.
type configValue struct {
	value  consteval.Value
	merged *phpArray
}

func evaluated(value consteval.Value) configValue { return configValue{value: value, merged: nil} }

func mergedValue(arr *phpArray) configValue {
	return configValue{value: consteval.Value{}, merged: arr}
}

func unknownValue() configValue { return evaluated(consteval.UnknownValue()) }

func (c configValue) known() bool { return c.merged != nil || c.value.Kind() != consteval.Unknown }

func (c configValue) isArray() bool { return c.merged != nil || c.value.Kind() == consteval.Array }

func (c configValue) isNull() bool { return c.merged == nil && c.value.Kind() == consteval.Null }

func (c configValue) array() (*phpArray, bool) {
	if c.merged != nil {
		return c.merged, true
	}

	if c.value.Kind() != consteval.Array {
		return nil, false
	}

	items := c.value.Items()
	arr := &phpArray{entries: make([]arrayEntry, 0, len(items)), partial: !c.value.Complete(), unknown: 0, next: 0}

	for _, item := range items {
		entry := itemEntry(item)
		if !entry.known {
			arr.pushUnknown(entry.value)

			continue
		}

		arr.entries = append(arr.entries, entry)
		if entry.key.isInt {
			arr.next = max(arr.next, entry.key.num+1)
		}
	}

	return arr, true
}

func (c configValue) lookup(key string) (configValue, bool) {
	if c.merged != nil {
		return c.merged.lookup(stringKey(key))
	}

	if value, found := c.value.Lookup(key); found {
		return evaluated(value), true
	}

	if c.value.Complete() {
		return evaluated(consteval.Value{}), false
	}

	return unknownValue(), false
}

func (c configValue) export() (any, bool) {
	if c.merged != nil {
		return exportEntries(c.merged.entries, sameEntry, c.merged.certain())
	}

	value := c.value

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
		return exportEntries(value.Items(), itemEntry, value.Complete())
	case consteval.Path, consteval.ThisFile, consteval.Composite, consteval.Unknown:
		return nil, true
	}

	return nil, true
}

func sameEntry(entry arrayEntry) arrayEntry { return entry }

func itemEntry(item consteval.Item) arrayEntry {
	if num, isInt := item.Key.Int(); isInt {
		return arrayEntry{key: intKey(num), known: true, value: evaluated(item.Value)}
	}

	text, isText := item.Key.Text()

	return arrayEntry{key: arrayKey{str: text, num: 0, isInt: false}, known: isText, value: evaluated(item.Value)}
}

func exportEntries[E any](entries []E, entryOf func(E) arrayEntry, certain bool) (any, bool) {
	lossy := !certain

	if isList(entries, entryOf) {
		out := make([]any, len(entries))

		for i, element := range entries {
			var elemLossy bool

			out[i], elemLossy = entryOf(element).value.export()
			lossy = lossy || elemLossy
		}

		return out, lossy
	}

	out := make(map[string]any, len(entries))

	for _, element := range entries {
		entry := entryOf(element)
		if !entry.known {
			continue
		}

		value, elemLossy := entry.value.export()
		out[entry.key.String()] = value
		lossy = lossy || elemLossy
	}

	return out, lossy
}

func isList[E any](entries []E, entryOf func(E) arrayEntry) bool {
	for i, element := range entries {
		if entry := entryOf(element); !entry.known || !entry.key.isInt || entry.key.num != int64(i) {
			return false
		}
	}

	return true
}

type arrayEntry struct {
	key   arrayKey
	known bool
	value configValue
}

type phpArray struct {
	entries []arrayEntry
	partial bool
	unknown int
	next    int64
}

func newArray() *phpArray {
	return &phpArray{entries: nil, partial: false, unknown: 0, next: 0}
}

func (arr *phpArray) certain() bool { return !arr.partial && arr.unknown == 0 }

func (arr *phpArray) lookup(key arrayKey) (configValue, bool) {
	for _, entry := range arr.entries {
		if entry.known && entry.key == key {
			return entry.value, true
		}
	}

	if arr.certain() {
		return evaluated(consteval.Value{}), false
	}

	return unknownValue(), false
}

func (arr *phpArray) set(key arrayKey, value configValue) {
	if key.isInt && key.num >= arr.next {
		arr.next = key.num + 1
	}

	for i, entry := range arr.entries {
		if entry.known && entry.key == key {
			arr.entries[i].value = value

			return
		}
	}

	arr.entries = append(arr.entries, arrayEntry{key: key, known: true, value: value})
}

func (arr *phpArray) pushUnknown(value configValue) {
	arr.entries = append(arr.entries, arrayEntry{key: intKey(0), known: false, value: value})
	arr.unknown++
}

func (arr *phpArray) with(key arrayKey, value configValue) *phpArray {
	out := &phpArray{entries: slices.Clone(arr.entries), partial: arr.partial, unknown: arr.unknown, next: arr.next}
	out.set(key, value)

	return out
}

func (arr *phpArray) merged(over *phpArray) *phpArray {
	out := &phpArray{
		entries: make([]arrayEntry, 0, len(arr.entries)+len(over.entries)),
		partial: arr.partial || over.partial,
		unknown: 0,
		next:    0,
	}

	for _, entry := range slices.Concat(arr.entries, over.entries) {
		switch {
		case !entry.known:
			out.pushUnknown(entry.value)
		case entry.key.isInt:
			out.set(intKey(out.next), entry.value)
		default:
			out.set(entry.key, entry.value)
		}
	}

	return out
}

const phpPrecision = 14

// PHPString converts a value the way PHP's string conversion does: null and
// false are "", true is "1", floats as phpFloatString renders them, arrays
// are "Array".
func PHPString(val any) string {
	switch typed := val.(type) {
	case nil:
		return ""
	case bool:
		if typed {
			return "1"
		}

		return ""
	case string:
		return typed
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return phpFloatString(typed)
	case []any, map[string]any:
		return "Array"
	default:
		return fmt.Sprint(val)
	}
}

func phpFloatString(value float64) string {
	switch {
	case math.IsNaN(value):
		return "NAN"
	case math.IsInf(value, 1):
		return "INF"
	case math.IsInf(value, -1):
		return "-INF"
	}

	formatted := strconv.FormatFloat(value, 'g', phpPrecision, 64)

	mantissa, exponent, scientific := strings.Cut(formatted, "e")
	if !scientific {
		return formatted
	}

	if phpTieRoundsDown(value) {
		mantissa, _, _ = strings.Cut(strconv.FormatFloat(value, 'e', phpPrecision-1, 64), "e")
	}

	if !strings.Contains(mantissa, ".") {
		mantissa += ".0"
	}

	return mantissa + "E" + exponent[:1] + strings.TrimLeft(exponent[1:], "0")
}

func phpTieRoundsDown(value float64) bool {
	abs := math.Abs(value)
	if abs < math.Pow10(phpPrecision) || abs >= math.Pow10(phpPrecision+1) || abs != math.Trunc(abs) {
		return false
	}

	whole := int64(abs)

	return whole%10 == 5 && whole/10%2 == 0
}

// PHPTruthy reports PHP truthiness: null, false, 0, 0.0, "", "0" and empty
// arrays are false; everything else is true.
func PHPTruthy(val any) bool {
	switch typed := val.(type) {
	case nil:
		return false
	case bool:
		return typed
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		return !slices.Contains([]string{"", "0"}, typed)
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return true
	}
}
