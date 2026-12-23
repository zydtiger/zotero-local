{
  description = "Local Zotero 7 read and approval-bound PDF import CLI";

  inputs = {
    nixpkgs.url = "github:nixos/nixpkgs/nixpkgs-unstable";
  };

  outputs =
    { self, nixpkgs }:
    let
      lib = nixpkgs.lib;
      systems = [
        "aarch64-darwin"
        "x86_64-darwin"
        "aarch64-linux"
        "x86_64-linux"
      ];
      forAllSystems = f: lib.genAttrs systems (system: f system (import nixpkgs { inherit system; }));
    in
    {
      packages = forAllSystems (
        _system: pkgs:
        let
          zotero-local = pkgs.buildGoModule {
            pname = "zotero-local";
            version = "0.1.0";

            src = lib.fileset.toSource {
              root = ./.;
              fileset = lib.fileset.unions [
                ./go.mod
                ./go.sum
                ./cmd
                ./internal
                ./LICENSE
                ./README.md
              ];
            };

            vendorHash = "sha256-weEYdm3qHDVX6xr+0Phtn5zd+oSwB0mCHI28xRyMiak=";
            subPackages = [ "cmd/zotero-local" ];

            env.CGO_ENABLED = 0;
            ldflags = [
              "-s"
              "-w"
            ];

            postInstall = ''
              install -Dm644 LICENSE "$out/share/licenses/zotero-local/LICENSE"
              install -Dm644 README.md "$out/share/doc/zotero-local/README.md"
            '';

            doInstallCheck = true;
            installCheckPhase = ''
              runHook preInstallCheck
              "$out/bin/zotero-local" --help >/dev/null 2>&1
              runHook postInstallCheck
            '';

            meta = {
              description = "Local Zotero 7 read and approval-bound PDF import CLI";
              homepage = "https://github.com/zydtiger/zotero-local";
              license = lib.licenses.mit;
              platforms = systems;
              mainProgram = "zotero-local";
            };
          };
        in
        {
          inherit zotero-local;
          default = zotero-local;
        }
      );

      checks = forAllSystems (
        system: _pkgs: {
          default = self.packages.${system}.default;
        }
      );
    };
}
