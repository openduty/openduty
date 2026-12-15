{
  description = "OpenDuty: self-hosted on-call and incident paging. This flake packages the check agent for Nix and NixOS.";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f system nixpkgs.legacyPackages.${system});
      version = nixpkgs.lib.fileContents ./deploy/nix/version;
      # go.mod says which Go it needs. nixpkgs is used as it is when its Go is new enough; when it is older (it was, when this
      # was written: 1.27.4 against 1.27.5) the toolchain is built from the official source tarball, pinned by deploy/nix/go-src-hash.
      goRequired = builtins.head (builtins.match ".*\ngo ([0-9.]+)\n.*" (builtins.readFile ./go.mod));
      mkAgent = pkgs:
        let
          go =
            if nixpkgs.lib.versionAtLeast pkgs.go.version goRequired then pkgs.go
            else pkgs.go.overrideAttrs (_: {
              version = goRequired;
              src = pkgs.fetchurl {
                url = "https://go.dev/dl/go${goRequired}.src.tar.gz";
                hash = nixpkgs.lib.fileContents ./deploy/nix/go-src-hash;
              };
            });
        in
        pkgs.callPackage ./deploy/nix/package.nix {
          inherit version;
          rev = self.shortRev or self.dirtyShortRev or null;
          buildGoModule = pkgs.buildGoModule.override { inherit go; };
        };
    in
    {
      packages = forAll (system: pkgs: rec {
        openduty-agent = mkAgent pkgs;
        default = openduty-agent;
      });

      overlays.default = final: _prev: { openduty-agent = mkAgent final; };

      nixosModules.default = { lib, pkgs, ... }: {
        imports = [ ./deploy/nix/module.nix ];
        services.openduty-agent.package = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.openduty-agent;
      };

      checks = nixpkgs.lib.genAttrs [ "x86_64-linux" "aarch64-linux" ] (system:
        let pkgs = nixpkgs.legacyPackages.${system}; in {
          # Boots a NixOS machine with the module and checks the service runs sandboxed. Needs KVM: run on a Linux host.
          module = pkgs.testers.runNixOSTest (import ./deploy/nix/vm-test.nix { inherit self; });
        });
    };
}
