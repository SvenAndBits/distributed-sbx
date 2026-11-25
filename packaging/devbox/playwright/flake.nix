{
  description = "The Playwright browsers the suites drive: Chromium and Firefox, no WebKit";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/c4baab4dfb6397c20425c30441a93edf702cd1b3";

  outputs = { nixpkgs, ... }:
    {
      packages = nixpkgs.lib.genAttrs [ "x86_64-linux" "aarch64-linux" "aarch64-darwin" ] (system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          # microsoft/playwright v1.65.0 packages/playwright-core/browsers.json,
          # checked against the installed npm driver by playwright-pair.test.ts.
          catalog = (builtins.fromJSON (builtins.readFile ./browsers.json)).browsers;
          hashes = builtins.fromJSON (builtins.readFile ./hashes.json);
          recipes = "${nixpkgs}/pkgs/development/web/playwright";
          # Reuse upstream's native library wrapping, but fetch the exact archives
          # selected by our npm driver, not nixpkgs' older Playwright release.
          browser = name:
            let
              entry = builtins.head (builtins.filter (item: item.name == name) catalog);
            in pkgs.callPackage "${recipes}/${name}.nix" ({
              inherit system;
              inherit (entry) revision;
              throwSystem = throw "Unsupported Playwright platform: ${system}";
              fetchzip = args: pkgs.fetchzip (args // { hash = hashes.${name}.${system}; });
            } // nixpkgs.lib.optionalAttrs (nixpkgs.lib.hasPrefix "chromium" name) {
              inherit (entry) browserVersion;
            } // nixpkgs.lib.optionalAttrs (name == "chromium") {
              fontconfig_file = pkgs.makeFontsConf { fontDirectories = [ ]; };
            });
        in {
          default = pkgs.linkFarm "playwright-1.65.0-browsers" (map (name:
            let entry = builtins.head (builtins.filter (item: item.name == name) catalog);
            in {
              name = "${builtins.replaceStrings [ "-" ] [ "_" ] name}-${entry.revision}";
              path = browser name;
            }) [ "chromium" "chromium-headless-shell" "firefox" "ffmpeg" ]);
        });
    };
}
