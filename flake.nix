{
  description = "SlopKit Jetlag: the `jetlag` CLI";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { nixpkgs, ... }:
    let
      systems = [ "x86_64-linux" ]; # epochd, and so Jetlag, is Linux x86-64 only
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (
        pkgs:
        let
          built = pkgs.callPackage ./nix/package.nix { };
        in
        {
          inherit (built) jetlag;
          default = built.jetlag;
          # A two-node cluster in VMs. Not a flake check: it needs KVM.
          kubernetes-test = pkgs.callPackage ./nix/kubernetes-test.nix { inherit (built) jetlag; };
        }
      );
    };
}
