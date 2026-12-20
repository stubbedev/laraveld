package laravel

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type unresolved struct{}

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

func keyOf(value any) (arrayKey, bool) {
	switch typed := value.(type) {
	case nil:
		return stringKey(""), true
	case bool:
		if typed {
			return intKey(1), true
		}

		return intKey(0), true
	case int64:
		return intKey(typed), true
	case float64:
		return intKey(int64(typed)), true
	case string:
		return stringKey(typed), true
	default:
		return intKey(0), false
	}
}

type arrayEntry struct {
	key   arrayKey
	known bool
	value any
}

type phpArray struct {
	entries []arrayEntry
	partial bool
	unknown int
	next    int64
}

func newList(values ...any) *phpArray {
	out := &phpArray{
		entries: make([]arrayEntry, len(values)), partial: false, unknown: 0, next: int64(len(values)),
	}
	for i, value := range values {
		out.entries[i] = arrayEntry{key: intKey(int64(i)), known: true, value: value}
	}

	return out
}

func (arr *phpArray) certain() bool { return !arr.partial && arr.unknown == 0 }

func (arr *phpArray) lookup(key arrayKey) (any, bool) {
	for _, entry := range arr.entries {
		if entry.known && entry.key == key {
			return entry.value, true
		}
	}

	if arr.certain() {
		return nil, false
	}

	return unresolved{}, false
}

func (arr *phpArray) set(key arrayKey, value any) {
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

func (arr *phpArray) push(value any) {
	if !arr.certain() {
		arr.pushUnknown(value)

		return
	}

	arr.set(intKey(arr.next), value)
}

func (arr *phpArray) pushUnknown(value any) {
	arr.entries = append(arr.entries, arrayEntry{key: intKey(0), known: false, value: value})
	arr.unknown++
}

func (arr *phpArray) with(key arrayKey, value any) *phpArray {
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

func (arr *phpArray) isList() bool {
	for i, entry := range arr.entries {
		if !entry.known || !entry.key.isInt || entry.key.num != int64(i) {
			return false
		}
	}

	return true
}

func exportValue(value any) (any, bool) {
	switch typed := value.(type) {
	case unresolved:
		return nil, true
	case *phpArray:
		return exportArray(typed)
	default:
		return value, false
	}
}

func exportArray(arr *phpArray) (any, bool) {
	lossy := !arr.certain()

	if arr.isList() {
		out := make([]any, len(arr.entries))

		for i, entry := range arr.entries {
			var elemLossy bool

			out[i], elemLossy = exportValue(entry.value)
			lossy = lossy || elemLossy
		}

		return out, lossy
	}

	out := make(map[string]any, len(arr.entries))

	for _, entry := range arr.entries {
		if !entry.known {
			continue
		}

		value, elemLossy := exportValue(entry.value)
		out[entry.key.String()] = value
		lossy = lossy || elemLossy
	}

	return out, lossy
}

func identical(left, right any) any {
	if !isResolved(left) || !isResolved(right) {
		return unresolved{}
	}

	leftArr, leftIsArr := left.(*phpArray)
	rightArr, rightIsArr := right.(*phpArray)

	if !leftIsArr || !rightIsArr {
		return left == right
	}

	return identicalArrays(leftArr, rightArr)
}

func identicalArrays(left, right *phpArray) any {
	if !left.certain() || !right.certain() {
		return unresolved{}
	}

	if len(left.entries) != len(right.entries) {
		return false
	}

	for i, entry := range left.entries {
		if entry.key != right.entries[i].key {
			return false
		}

		result := identical(entry.value, right.entries[i].value)
		if same, known := result.(bool); !known || !same {
			return result
		}
	}

	return true
}

func stringValues(value any) []string {
	arr, isArr := value.(*phpArray)
	if !isArr {
		return nil
	}

	out := make([]string, 0, len(arr.entries))

	for _, entry := range arr.entries {
		if text, isText := entry.value.(string); isText {
			out = append(out, text)
		}
	}

	return out
}

func isResolved(value any) bool {
	_, unknown := value.(unresolved)

	return !unknown
}

func truthy(value any) any {
	switch typed := value.(type) {
	case unresolved:
		return unresolved{}
	case *phpArray:
		if len(typed.entries) == 0 && typed.partial {
			return unresolved{}
		}

		return len(typed.entries) > 0
	default:
		return PHPTruthy(value)
	}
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
	case []any, map[string]any, *phpArray:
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
	case *phpArray:
		return len(typed.entries) > 0
	default:
		return true
	}
}

func phpNumber(val any) any {
	switch typed := val.(type) {
	case bool:
		if typed {
			return int64(1)
		}

		return int64(0)
	case int64, float64:
		return typed
	case string:
		lead := leadingNumber.FindString(strings.TrimLeft(typed, phpSpaceChars))

		num, err := strconv.ParseInt(lead, 10, 64)
		if err == nil {
			return num
		}

		float, _ := strconv.ParseFloat(lead, 64)

		return float
	default:
		return int64(0)
	}
}

func phpFloat(val any) float64 {
	switch num := phpNumber(val).(type) {
	case int64:
		return float64(num)
	case float64:
		return num
	default:
		return 0
	}
}

func phpInt(val any) int64 {
	switch num := phpNumber(val).(type) {
	case int64:
		return num
	case float64:
		if math.IsNaN(num) || math.IsInf(num, 0) {
			return 0
		}

		return int64(num)
	default:
		return 0
	}
}

var leadingNumber = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?`)
