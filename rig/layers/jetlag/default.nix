# Layer: the `jetlag` CLI, which shifts the clock that running processes see,
# built from this repository, so the layer is always the version it is read
# from. Jetlag builds against the slopkit/epochd fork, a public GitLab project
# that its package fetches by tag and commit.
{ pkgs, ... }:
let
  repo = ../../..;
  built = pkgs.callPackage (repo + "/nix/package.nix") { };
in
{
  description = "SlopKit Jetlag: the `jetlag` CLI, which shifts the clock that running processes see without restarting them.";

  # What `rig publish` archives: the layer needs the rest of the repository,
  # whose flake has this layer as `layer`.
  source = repo;

  packages = [ built.jetlag ];

  secrets = {
    JETLAG_URL = {
      description = "Jetlag API of a Controlled Environment (jetlag --server URL); without it Jetlag acts in-process";
      required = false;
    };
    JETLAG_TOKEN = {
      description = "Token for a Jetlag API that is not loopback-only";
      required = false;
    };
  };

  sandbox = {
    fs.writeAllow = [
      "/workspace"
      "/home/agent"
    ];
  };

  files."AGENTS.md" = {
    source = ./AGENTS.md;
    mergeable = true;
  };
}
