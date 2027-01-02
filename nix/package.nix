# The `jetlag` CLI. `callPackage`-able on its own, so the Rig layer
# (rig/layers/jetlag) and other repos can build it without evaluating this
# repository's flake.
#
# go.mod replaces epochd with ./third_party/epochd, the slopkit/epochd fork at
# the pin in epochd.json (scripts/epochd.sh does the same checkout in the dev
# shell). The fork is an internal GitLab project: evaluating this needs git
# credentials for it, unless `epochdSrc` is passed in.
{ lib, buildGoModule, go, go_1_27 ? null, runCommand
, removeReferencesTo, tzdata, iana-etc, mailcap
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
  version = "0.3.0";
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
    # The vendored modules include the fork: a new pin in epochd.json needs a new
    # hash here. With the old one, Nix builds against the old fork.
    vendorHash = "sha256-EX3U2sukXW2wEKOt7t2PE+zvFfwVcBf5ssq+S1MJgQA=";
    subPackages = [ "cmd/jetlag" ];
    env.CGO_ENABLED = "0";
    ldflags = [ "-s" "-w" "-X gitlab.techtailors.net/slopkit/jetlag/internal/cli.Version=${version}" ];
    # The integration tests ptrace real processes; run the suite in the dev
    # shell (`go test ./...`), not in the sandbox.
    doCheck = false;
    # nixpkgs' Go compiles in the store paths of tzdata, iana-etc and mailcap
    # (time zones, /etc/protocols and /etc/services, mime.types). The released
    # binary runs in place on hosts without /nix/store (cram.toml: relocatable),
    # where those paths never exist, yet they were 3 of the 4 store paths in
    # the artifact: 289,065 of 9,656,167 bytes, and a first run unpacked
    # 12.8 MB instead of 10.2 MB. Without them time zones still come from the
    # host's zoneinfo. A port given by a name outside Go's own table
    # (`--listen :http-alt`) only ever resolved where that iana-etc path
    # existed, in a Nix-built image: it needs a number there now.
    nativeBuildInputs = [ removeReferencesTo ];
    postFixup = ''
      remove-references-to -t ${tzdata} -t ${iana-etc} -t ${mailcap} $out/bin/jetlag
    '';
    disallowedReferences = [ tzdata iana-etc mailcap ];
    meta = {
      description = "Shifts the clock that running processes see, without restarting them (wraps epochd)";
      mainProgram = "jetlag";
    };
  };
}
