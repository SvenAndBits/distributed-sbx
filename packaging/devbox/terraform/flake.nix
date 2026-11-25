{
  description = "Official Terraform binaries for the provider-free SSH proofs";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/c4baab4dfb6397c20425c30441a93edf702cd1b3";
  inputs.nixpkgs-intel-mac.url = "github:NixOS/nixpkgs/57f1c8965649ce5bcac5118a0d2e41f1fbdc56e5";

  outputs = { nixpkgs, nixpkgs-intel-mac, ... }:
    let
      version = "1.17.1";
      # https://releases.hashicorp.com/terraform/1.17.1/terraform_1.17.1_SHA256SUMS
      archives = {
        x86_64-linux = {
          platform = "linux_amd64";
          sha256 = "4638628058e71a55212b1c563712eac03b902128f40740f3dc8174df12135061";
        };
        aarch64-linux = {
          platform = "linux_arm64";
          sha256 = "988e950a1c23058093b0e66ab2d5fb53fc18345ecfbd5871acf51dbac9325edd";
        };
        x86_64-darwin = {
          platform = "darwin_amd64";
          sha256 = "fde92387cf9c0de74255003c85291f8fbede54585c10d0635ca7a43633d4d171";
        };
        aarch64-darwin = {
          platform = "darwin_arm64";
          sha256 = "b1ecb3fe0d0a0290c1ab6f83d967d43f25da05d0b671ee0fb355252268dce95a";
        };
      };
    in {
      packages = nixpkgs.lib.genAttrs (builtins.attrNames archives) (system:
        let
          # Platform selection: unstable no longer supplies an Intel Mac stdenv.
          packageSet = if system == "x86_64-darwin" then nixpkgs-intel-mac else nixpkgs;
          pkgs = import packageSet { inherit system; config.allowUnfree = true; };
          archive = archives.${system};
        in {
          default = pkgs.stdenvNoCC.mkDerivation {
            pname = "terraform-bin";
            inherit version;
            src = pkgs.fetchurl {
              url = "https://releases.hashicorp.com/terraform/${version}/terraform_${version}_${archive.platform}.zip";
              inherit (archive) sha256;
            };
            nativeBuildInputs = [ pkgs.unzip ];
            sourceRoot = ".";
            dontConfigure = true;
            dontBuild = true;
            # Preserve upstream bytes: Linux binaries are static; macOS binaries
            # retain their upstream signatures. No Go build or Nix loader rewrite.
            dontFixup = true;
            installPhase = ''
              runHook preInstall
              install -Dm755 terraform "$out/bin/terraform"
              install -Dm644 LICENSE.txt "$out/share/licenses/terraform/LICENSE.txt"
              runHook postInstall
            '';
            meta = {
              mainProgram = "terraform";
              platforms = builtins.attrNames archives;
              license = pkgs.lib.licenses.bsl11;
            };
          };
        });
    };
}
