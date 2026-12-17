{
  description = "tunneld: slice and share your machine on a public URL";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forEachSystem =
        buildOutputs: nixpkgs.lib.genAttrs systems (system: buildOutputs nixpkgs.legacyPackages.${system});
    in
    {
      packages = forEachSystem (pkgs: {
        default = pkgs.buildGoModule (tunneldPackage: {
          pname = "tunneld";
          # nix-<the commit it's built from>, as `tunneld version` reports it.
          version = "nix-${self.shortRev or self.dirtyShortRev or "unknown"}";
          src = self;
          vendorHash = "sha256-Psq2eO3oLqfMkdlAeDk5P2KETJxMm3SAZkYfUqsDphU=";
          subPackages = [ "." ];
          env.CGO_ENABLED = 0;
          ldflags = [
            "-s"
            "-w"
            "-X github.com/tunneld-it/tunneld/v1alpha1.version=${tunneldPackage.version}"
          ];
          meta.mainProgram = "tunneld";
        });
      });

      checks = forEachSystem (pkgs: {
        tunneld = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
        gofmt = pkgs.runCommand "tunneld-gofmt" { nativeBuildInputs = [ pkgs.go ]; } ''
          unformatted=$(cd ${self} && gofmt -l .)
          if [ -n "$unformatted" ]; then
            echo "gofmt found unformatted files:"
            echo "$unformatted"
            exit 1
          fi
          touch $out
        '';
      });

      devShells = forEachSystem (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gnumake
            # The npm launcher's tests and npm run dev.
            nodejs
            jq
          ];
        };
      });

      formatter = forEachSystem (pkgs: pkgs.nixfmt);
    };
}
