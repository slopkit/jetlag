# The `jetlag` CLI. `callPackage`-able on its own, so other repos (the Rig
# `jetlag` layer) can build it from a checkout of this one without evaluating
# its flake.
#
# go.mod replaces epochd with ./third_party/epochd, the slopkit/epochd fork at
# the pin in epochd.json (scripts/epochd.sh does the same checkout in the dev
# shell). The fork is an internal GitLab project: evaluating this needs git
# credentials for it, unless `epochdSrc` is passed in.
{ lib, buildGoModule, go, go_1_27 ? null, runCommand
, epochdSrc ? (
    let pin = lib.importJSON ./epochd.json; in
    builtins.fetchGit {
      url = pin.url;
      ref = "refs/tags/${pin.tag}";
      rev = pin.rev;
    }
  )
}:
let
  root = ../.;
  # go.mod says go 1.27. An older nixpkgs (Rig's) has it as go_1_27 only.
  goToolchain = if lib.versionAtLeast go.version "1.27" then go else go_1_27;
  version = "0.1.0";
  goSrc = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.unions [
      (root + "/go.mod")
      (root + "/go.sum")
      (root + "/cmd")
      (root + "/internal")
    ];
  };
  # The module's source with the fork where go.mod's replace expects it.
  src = runCommand "jetlag-src" { } ''
    cp -r ${goSrc} $out
    chmod -R u+w $out
    mkdir -p $out/third_party
    cp -r ${epochdSrc} $out/third_party/epochd
    chmod -R u+w $out/third_party
    rm -rf $out/third_party/epochd/.git
  '';
in
{
  jetlag = (buildGoModule.override { go = goToolchain; }) {
    pname = "jetlag";
    inherit version src;
    vendorHash = "sha256-dxo7jRuM5OCSw43ruH23Xka/8Amx2L3NaVxp7Jrp3SQ=";
    subPackages = [ "cmd/jetlag" ];
    env.CGO_ENABLED = "0";
    ldflags = [ "-s" "-w" "-X gitlab.techtailors.net/slopkit/jetlag/internal/cli.Version=${version}" ];
    # The integration tests ptrace real processes; run the suite in the dev
    # shell (`go test ./...`), not in the sandbox.
    doCheck = false;
    meta = {
      description = "Shifts the clock that running processes see, without restarting them (wraps epochd)";
      mainProgram = "jetlag";
    };
  };
}
