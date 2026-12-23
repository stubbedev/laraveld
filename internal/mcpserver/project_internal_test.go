package mcpserver

import (
	"path/filepath"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/testfs"
)

const fakePHPScript = "#!/bin/sh\nprintf '%s' \"$(basename \"$0\") $*\"\n"

func writeFakePHP(t *testing.T, name string) string {
	t.Helper()

	return testfs.Script(t, name, fakePHPScript)
}

func TestArtisanRunsTheConfiguredPHP(t *testing.T) {
	t.Parallel()

	fromFile := laraveltest.Files{devconfig.FileName: "php: [" + writeFakePHP(t, "file-php") + "]\n"}
	about := ask("artisan", `{"command": "about"}`)

	newToolClient(t, fromFile).check(t, map[string]toolCase{
		"config file": about.shows("file-php artisan about"),
	})
	newToolClientIn(t, fromFile, map[string]string{devconfig.PHPEnv: writeFakePHP(t, "env-php")}).
		check(t, map[string]toolCase{"environment first": about.shows("env-php artisan about")})
}

func TestToolsNameTheInvalidFileOfTheApp(t *testing.T) {
	t.Parallel()

	about := ask("artisan", `{"command": "about"}`)

	config := newToolClient(t, laraveltest.Files{devconfig.FileName: "php: php\nserve:\n  wrokers: 2\n"})
	config.check(t, map[string]toolCase{
		"config": about.shows(filepath.Join(config.root, devconfig.FileName)+":3:3", "/serve/wrokers").fails(),
	})

	env := newToolClient(t, laraveltest.Files{laravel.DotEnv: "APP_NAME=Acme\nAPP_URL='http://acme.test\n"})
	env.check(t, map[string]toolCase{
		"env": about.shows(
			filepath.Join(env.root, laravel.DotEnv) + ": invalid env file: line 2: missing closing quote",
		).fails(),
	})
}

func TestPHPRunsUnderTheEnvOfTheCall(t *testing.T) {
	t.Parallel()

	php := testfs.Script(t, "php", "#!/bin/sh\necho \"$APP_ENV $DB_DATABASE $MAIL_MAILER\"\n")
	client := newToolClient(t, laraveltest.Files{
		devconfig.FileName:                 "php: [" + php + "]\n",
		laravel.DotEnv:                     "APP_ENV=local\nDB_DATABASE=live\n",
		laravel.SpecificEnvFile("testing"): "DB_DATABASE=from_file\nMAIL_MAILER=log\n",
		"phpunit.xml":                      `<phpunit><php><env name="DB_DATABASE" value="from_phpunit"/></php></phpunit>`,
	})

	client.check(t, map[string]toolCase{
		"testing": ask("artisan", `{"command": "about", "env": "testing"}`).shows("testing from_phpunit log"),
		"live":    ask("artisan", `{"command": "about"}`).hides("live", "from_phpunit"),
	})
}

func TestEnvIsRefusedWhileTheConfigIsCached(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{
		"bootstrap/cache/config.php": `<?php return ['app' => ['name' => 'Cached']];`,
	}).check(t, map[string]toolCase{
		"testing": ask("config", `{"key": "app.name", "env": "testing"}`).shows("config:clear").fails(),
		"live":    ask("config", `{"key": "app.name"}`).shows("Cached"),
	})
}
