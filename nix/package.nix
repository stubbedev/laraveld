{
  perSystem = {
    inputs',
    lib,
    pkgs,
    self',
    ...
  }: {
    packages = {
      default = self'.packages.laraveld;
      laraveld = (pkgs.buildGoModule.override {go = inputs'.devtools.packages.go;}) rec {
        pname = "laraveld";
        # Release-managed: `just sync-flake <version>` rewrites this on a tag bump.
        version = "1.2.2";

        src = lib.fileset.toSource {
          root = ../.;
          fileset = lib.fileset.difference (lib.fileset.gitTracked ../.) (
            lib.fileset.unions [
              ../flake.nix
              ../flake.lock
              ../nix
            ]
          );
        };

        # buildGoModule fetches Go deps through the module proxy and hashes the
        # resulting vendor tree; `vendorHash` pins that hash so the sandboxed build
        # is reproducible. Bump after any `go get` / `go mod tidy` that changes
        # go.sum: `nix build` prints the expected hash on mismatch, or run
        # `just sync-flake`.
        # go-sum: e830c72aa0b695142abbb5093221a3a4ab885ac5fe5058d1d867fd44787b98fa
        vendorHash = "sha256-uid5VpsqiO0XK/wlEzRNxzUeW9ZwTP2kMOJ6szWb3lY=";

        subPackages = ["."];

        env.CGO_ENABLED = 0;

        ldflags = [
          "-s"
          "-w"
          "-X github.com/stubbedev/laraveld/version.Version=${version}"
        ];

        doCheck = true;

        nativeBuildInputs = [pkgs.installShellFiles];

        postInstall = lib.optionalString (pkgs.stdenv.buildPlatform.canExecute pkgs.stdenv.hostPlatform) ''
          installShellCompletion --cmd ${pname} \
            --bash <($out/bin/${pname} completion bash) \
            --fish <($out/bin/${pname} completion fish) \
            --zsh <($out/bin/${pname} completion zsh)
        '';

        meta = {
          description = "Laravel dev CLI (serve with reload, autoscaled queues, websockets) and MCP server";
          homepage = "https://github.com/stubbedev/laraveld";
          license = lib.licenses.mit;
          mainProgram = "laraveld";
          platforms = lib.platforms.unix;
        };
      };
    };

    apps = {
      default = self'.apps.laraveld;
      laraveld = {
        type = "app";
        program = lib.getExe self'.packages.laraveld;
      };
    };

    checks.build = self'.packages.laraveld;
  };
}
