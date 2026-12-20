package laravel

import (
	"cmp"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	phpLitTrue  = "true"
	phpLitFalse = "false"
	phpLitNull  = "null"

	envFunction   = "env"
	staticCallSep = "::"
	phpPathSep    = "/"

	phpTrimChars    = " \t\n\r\x00\x0B"
	phpTrimRange    = ".."
	phpSpaceChars   = " \t\n\r\v\f"
	storagePathEnv  = "LARAVEL_STORAGE_PATH"
	strClass        = `Illuminate\Support\Str`
	strAlias        = "Str"
	slugDefaultSep  = "-"
	snakeDefaultSep = "_"
	lowerLetters    = "abcdefghijklmnopqrstuvwxyz"
)

const (
	phpURLScheme = iota
	phpURLHost
	phpURLPort
	phpURLUser
	phpURLPass
	phpURLPath
	phpURLQuery
	phpURLFragment
)

type phpFunction struct {
	minArgs, maxArgs int
	call             func(scope *evalScope, args []any) any
}

func (fn phpFunction) accepts(args int) bool { return args >= fn.minArgs && args <= fn.maxArgs }

func phpConstant(name string) (any, bool) {
	texts := map[string]string{"PHP_EOL": "\n", "DIRECTORY_SEPARATOR": phpPathSep, "PATH_SEPARATOR": ":"}
	if value, known := texts[name]; known {
		return value, true
	}

	value, known := phpIntConstants()[name]

	return value, known
}

//nolint:mnd // the values PHP gives its constants
func phpIntConstants() map[string]int64 {
	return map[string]int64{
		"PHP_INT_MAX": math.MaxInt64, "PHP_INT_MIN": math.MinInt64, "PHP_INT_SIZE": 8,
		"PHP_URL_SCHEME": phpURLScheme, "PHP_URL_HOST": phpURLHost, "PHP_URL_PORT": phpURLPort,
		"PHP_URL_USER": phpURLUser, "PHP_URL_PASS": phpURLPass, "PHP_URL_PATH": phpURLPath,
		"PHP_URL_QUERY": phpURLQuery, "PHP_URL_FRAGMENT": phpURLFragment,
		"E_ERROR": 1, "E_WARNING": 2, "E_NOTICE": 8, "E_STRICT": 2048,
		"E_DEPRECATED": 8192, "E_USER_DEPRECATED": 16384, "E_ALL": 32767,
		"LOG_EMERG": 0, "LOG_ALERT": 1, "LOG_CRIT": 2, "LOG_ERR": 3,
		"LOG_WARNING": 4, "LOG_NOTICE": 5, "LOG_INFO": 6, "LOG_DEBUG": 7,
		"LOG_KERN": 0, "LOG_USER": 8, "LOG_MAIL": 16, "LOG_DAEMON": 24,
		"LOG_AUTH": 32, "LOG_SYSLOG": 40, "LOG_LPR": 48, "LOG_NEWS": 56,
		"LOG_UUCP": 64, "LOG_CRON": 72, "LOG_AUTHPRIV": 80,
		"LOG_LOCAL0": 128, "LOG_LOCAL1": 136, "LOG_LOCAL2": 144, "LOG_LOCAL3": 152,
		"LOG_LOCAL4": 160, "LOG_LOCAL5": 168, "LOG_LOCAL6": 176, "LOG_LOCAL7": 184,
		"LOG_PID": 1, "LOG_CONS": 2, "LOG_ODELAY": 4, "LOG_NDELAY": 8,
		"LOG_PERROR": 32,
	}
}

//nolint:mnd // the arity PHP gives each function
func phpFunctions() map[string]phpFunction {
	return map[string]phpFunction{
		"explode":       {minArgs: 2, maxArgs: 2, call: phpExplode},
		"implode":       {minArgs: 1, maxArgs: 2, call: phpImplode},
		"join":          {minArgs: 1, maxArgs: 2, call: phpImplode},
		"trim":          phpTrimFunc(strings.Trim),
		"ltrim":         phpTrimFunc(strings.TrimLeft),
		"rtrim":         phpTrimFunc(strings.TrimRight),
		"array_filter":  {minArgs: 1, maxArgs: 1, call: phpArrayFilter},
		"array_merge":   {minArgs: 0, maxArgs: math.MaxInt, call: phpArrayMerge},
		"parse_url":     {minArgs: 1, maxArgs: 2, call: phpParseURL},
		"realpath":      {minArgs: 1, maxArgs: 1, call: phpRealpath},
		"dirname":       {minArgs: 1, maxArgs: 2, call: phpDirname},
		"gethostname":   {minArgs: 0, maxArgs: 0, call: phpGethostname},
		"strtolower":    phpStringFunc(strings.ToLower),
		"strtoupper":    phpStringFunc(strings.ToUpper),
		"base_path":     laravelPath(""),
		"app_path":      laravelPath(laravelAppDir),
		"config_path":   laravelPath(laravelConfigDir),
		"database_path": laravelPath(laravelDBDir),
		"lang_path":     laravelPath("lang"),
		"public_path":   laravelPath("public"),
		"resource_path": laravelPath("resources"),
		"storage_path":  {minArgs: 0, maxArgs: 1, call: phpStoragePath},
	}
}

//nolint:mnd // the arity Laravel gives each method
func phpStaticMethods() map[string]phpFunction {
	methods := map[string]phpFunction{
		"slug":  {minArgs: 1, maxArgs: 2, call: strSlugMethod},
		"snake": {minArgs: 1, maxArgs: 2, call: strSnakeMethod},
		"lower": phpStringFunc(strings.ToLower),
		"upper": phpStringFunc(strings.ToUpper),
	}
	classes := []string{strClass, strAlias}

	out := make(map[string]phpFunction, len(classes)*len(methods))

	for method, fn := range methods {
		for _, class := range classes {
			out[strings.ToLower(class+staticCallSep+method)] = fn
		}
	}

	return out
}

func optionalString(args []any, index int, fallback string) string {
	if index >= len(args) {
		return fallback
	}

	return PHPString(args[index])
}

func phpStringFunc(convert func(string) string) phpFunction {
	return phpFunction{minArgs: 1, maxArgs: 1, call: func(_ *evalScope, args []any) any {
		if !isScalar(args[0]) {
			return unresolved{}
		}

		return convert(PHPString(args[0]))
	}}
}

func phpExplode(_ *evalScope, args []any) any {
	if !isScalar(args[0]) || !isScalar(args[1]) || PHPString(args[0]) == "" {
		return unresolved{}
	}

	parts := strings.Split(PHPString(args[1]), PHPString(args[0]))

	values := make([]any, len(parts))
	for i, part := range parts {
		values[i] = part
	}

	return newList(values...)
}

func phpImplode(_ *evalScope, args []any) any {
	sep := ""
	if len(args) > 1 {
		sep = PHPString(args[0])
	}

	arr, isArr := args[len(args)-1].(*phpArray)
	if !isArr || !arr.certain() {
		return unresolved{}
	}

	parts := make([]string, len(arr.entries))

	for i, entry := range arr.entries {
		if !isScalar(entry.value) {
			return unresolved{}
		}

		parts[i] = PHPString(entry.value)
	}

	return strings.Join(parts, sep)
}

//nolint:mnd // trim and its siblings take a string and optional characters
func phpTrimFunc(trim func(string, string) string) phpFunction {
	return phpFunction{minArgs: 1, maxArgs: 2, call: func(_ *evalScope, args []any) any {
		chars := optionalString(args, 1, phpTrimChars)
		if !isScalar(args[0]) || strings.Contains(chars, phpTrimRange) {
			return unresolved{}
		}

		return trim(PHPString(args[0]), chars)
	}}
}

func phpArrayFilter(_ *evalScope, args []any) any {
	arr, isArr := args[0].(*phpArray)
	if !isArr {
		return unresolved{}
	}

	out := &phpArray{entries: make([]arrayEntry, 0, len(arr.entries)), partial: arr.partial, unknown: 0, next: 0}

	for _, entry := range arr.entries {
		truth, known := truthy(entry.value).(bool)

		switch {
		case !known:
			out.partial = true
		case !truth:
		case !entry.known:
			out.pushUnknown(entry.value)
		default:
			out.set(entry.key, entry.value)
		}
	}

	return out
}

func phpArrayMerge(_ *evalScope, args []any) any {
	out := newList()

	for _, arg := range args {
		arr, isArr := arg.(*phpArray)
		if !isArr {
			return unresolved{}
		}

		out = out.merged(arr)
	}

	return out
}

func phpParseURL(_ *evalScope, args []any) any {
	if !isScalar(args[0]) {
		return unresolved{}
	}

	parsed, err := url.Parse(PHPString(args[0]))
	if err != nil {
		return unresolved{}
	}

	components := urlComponents(parsed)

	if len(args) == 1 {
		out := newList()

		for _, component := range components {
			if component.set {
				out.set(stringKey(component.name), component.value)
			}
		}

		return out
	}

	index, isInt := args[1].(int64)
	if !isInt || index < 0 || index >= int64(len(components)) {
		return unresolved{}
	}

	if component := components[index]; component.set {
		return component.value
	}

	return nil
}

type urlComponent struct {
	name  string
	value any
	set   bool
}

func urlComponents(parsed *url.URL) []urlComponent {
	password, hasPassword := parsed.User.Password()
	port, portErr := strconv.ParseInt(parsed.Port(), 10, 64)

	return []urlComponent{
		phpURLScheme:   {name: "scheme", value: parsed.Scheme, set: parsed.Scheme != ""},
		phpURLHost:     {name: "host", value: parsed.Hostname(), set: parsed.Hostname() != ""},
		phpURLPort:     {name: "port", value: port, set: portErr == nil},
		phpURLUser:     {name: "user", value: parsed.User.Username(), set: parsed.User != nil},
		phpURLPass:     {name: "pass", value: password, set: hasPassword},
		phpURLPath:     {name: "path", value: parsed.Path, set: parsed.Path != ""},
		phpURLQuery:    {name: "query", value: parsed.RawQuery, set: parsed.RawQuery != ""},
		phpURLFragment: {name: "fragment", value: parsed.Fragment, set: parsed.Fragment != ""},
	}
}

func phpRealpath(_ *evalScope, args []any) any {
	if !isScalar(args[0]) {
		return unresolved{}
	}

	abs, err := filepath.Abs(PHPString(args[0]))
	if err != nil {
		return unresolved{}
	}

	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return false
	}

	return resolved
}

func phpDirname(_ *evalScope, args []any) any {
	if !isScalar(args[0]) {
		return unresolved{}
	}

	levels := int64(1)

	if len(args) > 1 {
		var isInt bool
		if levels, isInt = args[1].(int64); !isInt || levels < 1 {
			return unresolved{}
		}
	}

	dir := PHPString(args[0])
	for range levels {
		trimmed := strings.TrimRight(dir, phpPathSep)
		if trimmed == "" {
			return cmp.Or(dir[:min(len(dir), 1)], ".")
		}

		dir = filepath.Dir(trimmed)
	}

	return dir
}

func phpGethostname(*evalScope, []any) any {
	name, err := os.Hostname()
	if err != nil {
		return false
	}

	return name
}

func joinPaths(base string, rel any) any {
	if !isScalar(rel) {
		return unresolved{}
	}

	path := PHPString(rel)
	if path == "" {
		return base
	}

	return base + phpPathSep + strings.TrimLeft(path, phpPathSep)
}

func laravelPath(dir string) phpFunction {
	return phpFunction{minArgs: 0, maxArgs: 1, call: func(scope *evalScope, args []any) any {
		base := scope.root
		if dir != "" {
			base += phpPathSep + dir
		}

		return joinPaths(base, append(args, "")[0])
	}}
}

func phpStoragePath(scope *evalScope, args []any) any {
	if scope.env == nil {
		return unresolved{}
	}

	base, set := scope.env.lookup(storagePathEnv)
	if !set {
		base = scope.root + phpPathSep + laravelStorageDir
	}

	return joinPaths(base, append(args, "")[0])
}

func strSlugMethod(_ *evalScope, args []any) any {
	if !isScalar(args[0]) {
		return unresolved{}
	}

	slug, ok := strSlug(PHPString(args[0]), optionalString(args, 1, slugDefaultSep))
	if !ok {
		return unresolved{}
	}

	return slug
}

func strSlug(title, sep string) (string, bool) {
	if sep == "" || !isASCII(title) {
		return "", false
	}

	flip := slugDefaultSep
	if sep == slugDefaultSep {
		flip = snakeDefaultSep
	}

	isSep := func(char byte) bool { return strings.IndexByte(sep, char) >= 0 }

	title = replaceRuns(title, func(char byte) bool { return char == flip[0] }, sep)
	title = strings.ReplaceAll(title, "@", sep+"at"+sep)
	title = strings.ToLower(title)
	kept := make([]byte, 0, len(title))

	for pos := range len(title) {
		if char := title[pos]; isSep(char) || isPHPSpace(char) || isAlphanumeric(char) {
			kept = append(kept, char)
		}
	}

	title = string(kept)
	title = replaceRuns(title, func(char byte) bool { return isSep(char) || isPHPSpace(char) }, sep)

	return strings.Trim(title, sep), true
}

func isPHPSpace(char byte) bool { return strings.IndexByte(phpSpaceChars, char) >= 0 }

func isAlphanumeric(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9'
}

func replaceRuns(text string, matches func(byte) bool, with string) string {
	var out strings.Builder

	out.Grow(len(text))

	for pos := 0; pos < len(text); {
		if !matches(text[pos]) {
			out.WriteByte(text[pos])
			pos++

			continue
		}

		out.WriteString(with)

		for pos < len(text) && matches(text[pos]) {
			pos++
		}
	}

	return out.String()
}

func strSnakeMethod(_ *evalScope, args []any) any {
	if !isScalar(args[0]) {
		return unresolved{}
	}

	value := PHPString(args[0])
	if !isASCII(value) {
		return unresolved{}
	}

	sep := optionalString(args, 1, snakeDefaultSep)

	if value != "" && strings.Trim(value, lowerLetters) == "" {
		return value
	}

	value = replaceRuns(ucwords(value), isPHPSpace, "")

	var out strings.Builder

	for i := range len(value) {
		if i > 0 && value[i] >= 'A' && value[i] <= 'Z' {
			out.WriteString(sep)
		}

		out.WriteByte(value[i])
	}

	return strings.ToLower(out.String())
}

func ucwords(value string) string {
	out := []byte(value)

	for i := range out {
		if (i == 0 || strings.IndexByte(phpSpaceChars, out[i-1]) >= 0) && out[i] >= 'a' && out[i] <= 'z' {
			out[i] -= 'a' - 'A'
		}
	}

	return string(out)
}

func isASCII(text string) bool {
	for i := range len(text) {
		if text[i] >= utf8.RuneSelf {
			return false
		}
	}

	return true
}

var phpNumericString = regexp.MustCompile(`^[ \t\n\r\v\f]*[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?[ \t\n\r\v\f]*$`)

func numericString(text string) (any, bool) {
	if !phpNumericString.MatchString(text) {
		return nil, false
	}

	return phpNumber(strings.TrimSpace(text)), true
}

func looseEqual(left, right any) any {
	if !isResolved(left) || !isResolved(right) {
		return unresolved{}
	}

	leftArr, leftIsArr := left.(*phpArray)
	rightArr, rightIsArr := right.(*phpArray)

	switch {
	case leftIsArr && rightIsArr:
		return looseArraysEqual(leftArr, rightArr)
	case leftIsArr || rightIsArr:
		return looseArrayScalarEqual(left, right)
	default:
		order, known := looseCompare(left, right)
		if !known {
			return unresolved{}
		}

		return order == 0
	}
}

func looseArrayScalarEqual(left, right any) any {
	truth, leftKnown := truthy(left).(bool)
	other, rightKnown := truthy(right).(bool)

	if !leftKnown || !rightKnown {
		return unresolved{}
	}

	return isBoolOrNull(left, right) && truth == other
}

func isBoolOrNull(values ...any) bool {
	for _, value := range values {
		switch value.(type) {
		case nil, bool:
			return true
		default:
		}
	}

	return false
}

func looseArraysEqual(left, right *phpArray) any {
	if !left.certain() || !right.certain() {
		return unresolved{}
	}

	if len(left.entries) != len(right.entries) {
		return false
	}

	for _, entry := range left.entries {
		other, found := right.lookup(entry.key)
		if !found {
			return false
		}

		result := looseEqual(entry.value, other)
		if same, known := result.(bool); !known || !same {
			return result
		}
	}

	return true
}

func looseCompare(left, right any) (int, bool) {
	if !isScalar(left) || !isScalar(right) {
		return 0, false
	}

	_, leftIsBool := left.(bool)
	_, rightIsBool := right.(bool)

	if text, isString := left.(string); isString && !rightIsBool {
		return stringCompare(text, right), true
	}

	if text, isString := right.(string); isString && !leftIsBool {
		return -stringCompare(text, left), true
	}

	if isBoolOrNull(left, right) {
		return boolCompare(PHPTruthy(left), PHPTruthy(right)), true
	}

	return cmp.Compare(phpFloat(left), phpFloat(right)), true
}

func stringCompare(text string, other any) int {
	if other == nil {
		return strings.Compare(text, "")
	}

	num, numeric := numericString(text)

	otherText, otherIsString := other.(string)
	if !otherIsString {
		if numeric {
			return cmp.Compare(phpFloat(num), phpFloat(other))
		}

		return strings.Compare(text, PHPString(other))
	}

	if otherNum, otherNumeric := numericString(otherText); numeric && otherNumeric {
		return cmp.Compare(phpFloat(num), phpFloat(otherNum))
	}

	return strings.Compare(text, otherText)
}

func boolCompare(left, right bool) int {
	switch {
	case left == right:
		return 0
	case left:
		return 1
	default:
		return -1
	}
}
