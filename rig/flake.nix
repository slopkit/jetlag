{
  description = "Jetlag's Rig workspace: the `jetlag` layer";

  # The workspace helper composes `rig.layers.base` (always) and the layers
  # under `layers/`. Another workspace takes the layer as an input with
  # `?dir=rig/layers/jetlag`.
  inputs = {
    rig.url = "git+https://gitlab.techtailors.net/slopkit/rig?ref=main";
    nixpkgs.follows = "rig/nixpkgs";
  };

  outputs =
    { rig, nixpkgs, ... }:
    let
      workspace = rig.lib.workspace {
        self = ./.;
        inherit rig nixpkgs;
      };
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system};
    in
    {
      inherit (workspace)
        layers
        packages
        crossTargets
        crossPackages
        ;
      inherit (workspace) rig;

      # The layer builds with Rig's nixpkgs, which is not the one of ../flake.nix.
      checks.${system}.jetlag-layer = pkgs.runCommand "check-layer-jetlag" { } ''
        "${workspace.packages.${system}.layers-jetlag-root}/bin/jetlag" version
        touch "$out"
      '';
    };
}
