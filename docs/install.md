# Install

Every channel installs one binary, `laraveld`, which is both the CLI and the
MCP server.

npm (auto-updating: `@latest` always fetches the newest release binary):

```sh
npx -y @stubbedev/laraveld@latest up
npm install -g @stubbedev/laraveld    # then: laraveld up
```

Composer (no Node at runtime, handy when the host already has PHP):

```sh
composer require --dev stubbedev/laraveld
vendor/bin/laraveld up
```

Homebrew:

```sh
brew install stubbedev/tap/laraveld
```

Nix (binary cache at `xilos.dev`):

```sh
nix run github:stubbedev/laraveld -- up
nix profile install github:stubbedev/laraveld
```

Go:

```sh
go install github.com/stubbedev/laraveld@latest
```

Release archives: every [GitHub release](https://github.com/stubbedev/laraveld/releases)
has `laraveld-<version>-<os>-<arch>.tar.gz` for linux amd64/arm64 and darwin
arm64, with a `checksums.txt`.

The npm package is a thin launcher that downloads the prebuilt binary for your
platform on install, or on first run if the install-time download was skipped.
The Composer package's launcher, `vendor/bin/laraveld`, downloads it on first
run. Both download each release's binary once per user, verify it against the
release's `checksums.txt` and keep it in `$XDG_CACHE_HOME/laraveld/<version>/`
(by default `~/.cache` on Linux, `~/Library/Caches` on macOS). Composer installs
run it from there; npm installs hardlink it, or copy it where the install is on
another filesystem. Delete old version directories to reclaim their space.
`LARAVELD_SKIP_DOWNLOAD=1` skips npm's install-time download. To download ahead
of time with Composer, in an image build for example, run
`vendor/bin/laraveld --version` as the user that will run laraveld.

To register the MCP server in the app's `.mcp.json`, run
`vendor/bin/laraveld mcp install` (see [MCP](mcp.md)).

### Upgrading the Composer package from 1.x

The package is no longer a Composer plugin: it needs no `allow-plugins` entry and
no longer edits `.mcp.json` on `composer install`. The binary at
`vendor/stubbedev/laraveld/bin/laraveld-native`, which 1.x put into `.mcp.json`,
is gone. Update the package, then run this once per app and commit the result:

```sh
vendor/bin/laraveld mcp install
```

Remove the `allow-plugins` entry only after the update: Composer needs it while
1.x is installed.

Shell completions: the Homebrew formula and the Nix package install bash, zsh
and fish completions. For other installs, generate them with
`laraveld completion <shell>`:

```sh
laraveld completion bash > ~/.local/share/bash-completion/completions/laraveld
laraveld completion zsh  > "${fpath[1]}/_laraveld"
laraveld completion fish > ~/.config/fish/completions/laraveld.fish
```

laraveld.yaml, server and queue behaviour: see [the README](../README.md) and the other pages in this directory.
