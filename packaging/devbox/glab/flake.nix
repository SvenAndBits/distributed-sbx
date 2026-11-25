{
  description = "Official GitLab CLI binaries for GitLab checkout and sandbox proofs";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/c4baab4dfb6397c20425c30441a93edf702cd1b3";
  inputs.nixpkgs-intel-mac.url = "github:NixOS/nixpkgs/57f1c8965649ce5bcac5118a0d2e41f1fbdc56e5";

  outputs = { nixpkgs, nixpkgs-intel-mac, ... }:
    let
      version = "1.128.0";
      # https://gitlab.com/gitlab-org/cli/-/releases/v1.128.0/downloads/checksums.txt
      archives = {
        x86_64-linux = {
          platform = "linux_amd64";
          sha256 = "bc024819e7598b19429a199cd87f640d98b2b67416d8ad796f19e4260b57a7c7";
        };
        aarch64-linux = {
          platform = "linux_arm64";
          sha256 = "60d0512085a8c1be7c5ef51aa7e4ee28213444cea0376b3260707d90489199ea";
        };
        x86_64-darwin = {
          platform = "darwin_amd64";
          sha256 = "741f8ce806751cf3e6381acb39284dbe0eb8d5c44a3f4ab6bf78fd91eb362e0b";
        };
        aarch64-darwin = {
          platform = "darwin_arm64";
          sha256 = "541cdde6a0f706b4b69fed9fb558b421a361f63408d072d78ffdf304aee04248";
        };
      };
    in {
      packages = nixpkgs.lib.genAttrs (builtins.attrNames archives) (system:
        let
          # Platform selection: unstable no longer supplies an Intel Mac stdenv.
          packageSet = if system == "x86_64-darwin" then nixpkgs-intel-mac else nixpkgs;
          pkgs = import packageSet { inherit system; };
          archive = archives.${system};
        in {
          default = pkgs.stdenvNoCC.mkDerivation {
            pname = "glab-bin";
            inherit version;
            src = pkgs.fetchurl {
              url = "https://gitlab.com/gitlab-org/cli/-/releases/v${version}/downloads/glab_${version}_${archive.platform}.tar.gz";
              inherit (archive) sha256;
            };
            sourceRoot = ".";
            dontConfigure = true;
            dontBuild = true;
            # Keep upstream static Linux binaries and signed macOS binaries intact.
            dontFixup = true;
            installPhase = ''
              runHook preInstall
              install -Dm755 bin/glab "$out/bin/glab"
              install -Dm644 LICENSE "$out/share/licenses/glab/LICENSE"
              runHook postInstall
            '';
            meta = {
              mainProgram = "glab";
              platforms = builtins.attrNames archives;
              license = pkgs.lib.licenses.mit;
            };
          };
        });
    };
}
