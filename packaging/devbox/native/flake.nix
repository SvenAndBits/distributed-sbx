{
  description = "Current native development tools not yet available in the Devbox index";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/c4baab4dfb6397c20425c30441a93edf702cd1b3";
  # 26.05 is the maintained package set for Intel Macs. Its Node and OpenSSL
  # recipes provide the same selected versions; source overrides below remain exact.
  inputs.nixpkgs-intel-mac.url = "github:NixOS/nixpkgs/57f1c8965649ce5bcac5118a0d2e41f1fbdc56e5";

  outputs = { nixpkgs, nixpkgs-intel-mac, ... }: {
    packages = nixpkgs.lib.genAttrs [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ] (system:
      let
        # Platform selection: unstable no longer supplies an Intel Mac stdenv.
        pkgs = (if system == "x86_64-darwin" then nixpkgs-intel-mac else nixpkgs).legacyPackages.${system};
        esbuildArchives = {
          x86_64-linux = { platform = "linux-x64"; hash = "sha256-lXO7IjOqsPnqdkfVzKlyYRPMF2jeYdZrFyZ/TbhEiPY="; };
          aarch64-linux = { platform = "linux-arm64"; hash = "sha256-qW2/pB0+9dvR7yKxwQ1Rh76SZ+hgk6hw8GQCp+yTFZY="; };
          x86_64-darwin = { platform = "darwin-x64"; hash = "sha256-q7anqJWq8swN82/sw78AQkef/sUaZDoFbVTpEJ8n21U="; };
          aarch64-darwin = { platform = "darwin-arm64"; hash = "sha256-GYDN4JdJCURSsg02/yZ1hcyz9ydJx7yXKRzZmWzPWio="; };
        };
        archive = esbuildArchives.${system};
        pnpmArchives = {
          x86_64-linux = { platform = "linux-x64-musl"; sha256 = "faaed5856527e4f1e8d5e16edf797c6e643cbe1521e3d15e2d791e8295489fb1"; };
          aarch64-linux = { platform = "linux-arm64-musl"; sha256 = "86c80eb744b1ff41ca7400bb1f8ca5fb522b2101da39ac93bd45f3bc652e5cfb"; };
          aarch64-darwin = { platform = "darwin-arm64"; sha256 = "9b647f634d7e8f23162c9d3d1d0e0950d1152402ca0f4c331583ed7c75cd3706"; };
        };
        nss = pkgs.callPackage (import "${nixpkgs}/pkgs/development/libraries/nss/generic.nix" {
          version = "3.133";
          hash = "sha256-WPKNBJvMhoiMbs75qNkzhni57LBEuDamEuQ20HYh75I=";
          filename = "latest.nix";
          versionRegex = "NSS_(\\d+)_(\\d+)(?:_(\\d+))?_RTM";
        }) { };
      in {
        nodejs = pkgs.nodejs_26;
        # Upstream's Go binaries need no Nix loader or runpath rewriting.
        esbuild = pkgs.stdenvNoCC.mkDerivation {
          pname = "esbuild";
          version = "0.28.2";
          src = pkgs.fetchurl {
            url = "https://registry.npmjs.org/@esbuild/${archive.platform}/-/${archive.platform}-0.28.2.tgz";
            inherit (archive) hash;
          };
          dontConfigure = true;
          dontBuild = true;
          dontFixup = true;
          installPhase = ''
            runHook preInstall
            install -Dm755 bin/esbuild "$out/bin/esbuild"
            runHook postInstall
          '';
          meta.mainProgram = "esbuild";
        };
        patchelf = pkgs.patchelf.overrideAttrs {
          version = "0.19.3";
          src = pkgs.fetchurl {
            url = "https://github.com/NixOS/patchelf/releases/download/0.19.3/patchelf-0.19.3.tar.bz2";
            hash = "sha256-INviPp28StdpB4qGetACwEKXoGn/k8lftyJC3VXU3W8=";
          };
        };
        glib = (pkgs.callPackage "${nixpkgs}/pkgs/by-name/gl/glib/package.nix" { }).overrideAttrs {
          version = "2.90.1";
          src = pkgs.fetchurl {
            url = "https://download.gnome.org/sources/glib/2.90/glib-2.90.1.tar.xz";
            hash = "sha256-k8lBqhfV6x1T/oODZfKai05TnCIqJW2XTsjzD8QT45Y=";
          };
        };
        nss-tools = nss.tools;
        openssl = pkgs.openssl_4_1;
        # Devbox profiles use shell buildInputs; select tools, not the dev output.
        btrfs-progs = pkgs.btrfs-progs.out;
        xvfb-run = pkgs.xvfb-run;
      } // pkgs.lib.optionalAttrs (builtins.hasAttr system pnpmArchives) {
        # Platform selection: pnpm's development consumers are Linux and Apple Silicon.
        pnpm = pkgs.stdenvNoCC.mkDerivation {
          pname = "pnpm";
          version = "12.18.0";
          src = pkgs.fetchurl {
            url = "https://github.com/pnpm/pnpm/releases/download/v12.18.0/pnpm-${pnpmArchives.${system}.platform}.tar.gz";
            inherit (pnpmArchives.${system}) sha256;
          };
          nativeBuildInputs = [ pkgs.makeWrapper pkgs.installShellFiles ];
          sourceRoot = ".";
          dontConfigure = true;
          dontBuild = true;
          # Keep static Linux bytes and native Mac signatures unchanged. The
          # adjacent node-gyp payload deliberately uses the selected Node on PATH.
          dontFixup = true;
          installPhase = ''
            runHook preInstall
            mkdir -p "$out/bin"
            cp -R pnpm dist "$out/bin/"
            makeWrapper "$out/bin/pnpm" "$out/bin/pnpx" --add-flags dlx
            ln -s pnpm "$out/bin/pn"
            ln -s pnpx "$out/bin/pnx"
          '' + pkgs.lib.optionalString (pkgs.stdenv.buildPlatform.canExecute pkgs.stdenv.hostPlatform) ''
            "$out/bin/pnpm" completion bash > pnpm.bash
            "$out/bin/pnpm" completion fish > pnpm.fish
            "$out/bin/pnpm" completion zsh > pnpm.zsh
            installShellCompletion pnpm.{bash,fish,zsh}
          '' + ''
            runHook postInstall
          '';
          meta = {
            mainProgram = "pnpm";
            platforms = builtins.attrNames pnpmArchives;
            license = pkgs.lib.licenses.mit;
          };
        };
      });
  };
}
