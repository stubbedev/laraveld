package laravel_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
)

const evalConfigName = "evaluated"

type evalCase struct {
	expr    string
	prelude string
	want    any
}

const unknownValue = "unknown"

func evaluates(expr string, want any) evalCase { return evalCase{expr: expr, prelude: "", want: want} }

func after(prelude, expr string, want any) evalCase {
	return evalCase{expr: expr, prelude: prelude, want: want}
}

func evalCases() []evalCase {
	strUse := `use Illuminate\Support\Str;`

	return []evalCase{
		after(`$x = 'Z';`, `"a{$x}b"`, "aZb"),
		evaluates(`"tab\there"`, "tab\there"),
		evaluates(`match (env('APP_ENV')) { 'local' => 'dev', default => 'prod' }`, "dev"),
		evaluates(`match (true) { false => 'no' }`, unknownValue),
		evaluates(`Foo::bar() ? 'same' : 'same'`, "same"),
		evaluates(`Foo::bar() ? 'a' : 'b'`, unknownValue),
		evaluates(`[...['a' => 1], 'b' => 2]`, map[string]any{"a": int64(1), "b": int64(2)}),
		evaluates(`[...['x'], ...['y']]`, []any{"x", "y"}),
		evaluates(`array_merge(['k' => 1, 5 => 'x'], ['k' => 2])`, map[string]any{"k": int64(2), "0": "x"}),
		evaluates(`LOG_USER`, int64(8)),
		evaluates(`\App\Models\User::class`, `App\Models\User`),
		after(`use App\Models\User;`, `User::class`, `App\Models\User`),
		evaluates(`storage_path('logs')`, "/srv/storage/logs"),
		evaluates(`PHP_INT_MAX + 1`, float64(math.MaxInt64)+1),
		evaluates(`7 / 2`, 3.5),
		evaluates(`8 / 2`, int64(4)),
		evaluates(`1 / 0`, unknownValue),
		evaluates(`'abc' * 2`, unknownValue),
		evaluates(`'5' + 3`, int64(8)),
		evaluates(`null == ''`, true),
		evaluates(`'abc' == 0`, false),
		evaluates(`'1e1' == '10'`, true),
		evaluates(`[] == false`, true),
		evaluates(`'0' == null`, false),
		evaluates(`1 === 1.0`, false),
		after(strUse, `Str::slug('Hello World')`, "hello-world"),
		after(strUse, `Str::snake('FooBar')`, "foo_bar"),
		after(strUse, `Str::snake('fooBar baz')`, "foo_bar_baz"),
		after(strUse, `Str::snake('Foo Bar')`, "foo_bar"),
		after(strUse, `Str::snake('foo')`, "foo"),
		evaluates(`implode(',', explode(' ', 'a b'))`, "a,b"),
		evaluates(`parse_url('redis://cache:6380/2', PHP_URL_PORT)`, int64(6380)),
		evaluates(`(int) '12abc'`, int64(12)),
		evaluates(`(bool) '0'`, false),
		evaluates(`(array) 'x'`, []any{"x"}),
		evaluates(`(string) 1.0`, "1"),
		evaluates(`-5`, int64(-5)),
		evaluates(`!env('MISSING', false)`, true),
		evaluates(`env('MISSING') ?? 'fallback'`, "fallback"),
		evaluates(`false && Foo::bar()`, false),
		evaluates(`true && Foo::bar()`, unknownValue),
		evaluates(`true xor false`, true),
		evaluates(`env('RETRIES', 3) * 2`, int64(14)),
		evaluates(`explode(',', 'a,b', 1)`, unknownValue),
		evaluates(
			`array_filter([Foo::KEY => env('MISSING'), 'kept' => 'x', 'gone' => 0])`,
			map[string]any{"kept": "x"},
		),
		evaluates(`extension_loaded('pdo_mysql') ? array_filter([Foo::KEY => env('MISSING')]) : []`, []any{}),
	}
}

func TestConfigEvaluatesPHPAsPHPDoes(t *testing.T) {
	t.Parallel()

	for _, test := range evalCases() {
		proj := laraveltest.Project(t, laraveltest.Files{
			laravel.DotEnv: "APP_ENV=local\nRETRIES=7\nLARAVEL_STORAGE_PATH=/srv/storage\n",
			laravel.AppConfigFile(evalConfigName): "<?php\n" + test.prelude + "\nreturn ['value' => " +
				test.expr + "];\n",
		})

		got, err := proj.Config(evalConfigName + ".value")
		if err != nil {
			t.Errorf("%s: %v", test.expr, err)

			continue
		}

		if test.want == unknownValue {
			if got.Found || !got.Lossy {
				t.Errorf("%s = %#v found=%v lossy=%v; want unknown", test.expr, got.Value, got.Found, got.Lossy)
			}

			continue
		}

		if !got.Found || got.Lossy || !reflect.DeepEqual(got.Value, test.want) {
			t.Errorf("%s = %#v found=%v lossy=%v; want %#v", test.expr, got.Value, got.Found, got.Lossy, test.want)
		}
	}
}
