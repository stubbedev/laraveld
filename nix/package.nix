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
        version = "2.3.0";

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

        # The hash of the modules as they are downloaded. That of a vendor tree
        # would also change with the packages the code imports.
        proxyVendor = true;

        # `vendorHash` pins the hash of the Go deps so the sandboxed build is
        # reproducible. Bump after any `go get` / `go mod tidy` that changes
        # go.sum: `nix build` prints the expected hash on mismatch, or run
        # `just sync-flake`.
        # go-sum: 8807e9158c5fc0b67ccdf7a124673d4227007698b7c7e349caab90448d146299
        vendorHash = "sha256-QS2/RJLKk8D2hs9HRbVJIFJvweS2UBmbmN+b08geAgg=";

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
