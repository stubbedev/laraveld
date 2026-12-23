package inspect

import (
	"encoding/json"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/mcptool/mcptooltest"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// appDebugConfig is the debug entry of Laravel's stock config/app.php.
const appDebugConfig = "<?php\nreturn ['debug' => (bool) env('APP_DEBUG', false)];\n"

func TestAppInfoReportsAppDebugAsTheBooleanTheAppReads(t *testing.T) {
	t.Parallel()

	for env, want := range map[string]bool{"APP_DEBUG=true\n": true, "APP_DEBUG=false\n": false, "": false} {
		proj := laraveltest.Project(t, laraveltest.Files{laravel.DotEnv: env, "config/app.php": appDebugConfig})

		res, err := appInfo(
			t.Context(),
			proj,
			appInfoArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Transitive: false},
		)
		if err != nil {
			t.Fatal(err)
		}

		text := mcptooltest.Text(t, res, mcptool.JSON)

		var info map[string]any

		err = json.Unmarshal([]byte(text), &info)
		if err != nil {
			t.Fatalf("decode %s: %v", text, err)
		}

		if got, isBool := info["app_debug"].(bool); !isBool || got != want {
			t.Errorf("app_debug with %q = %#v, want %v", env, info["app_debug"], want)
		}
	}
}
