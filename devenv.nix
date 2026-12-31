{ pkgs, config, ... }:
{
  # Jetlag wraps epochd (Go) and adds slopkit packaging.
  languages.go.enable = true;
  languages.rust = {
    enable = true;
    toolchainFile = ./rust-toolchain.toml;
  };

  packages = with pkgs; [
    curl
    file
    git
    jq
  ];

  enterShell = ''
    # go.mod replaces epochd with third_party/epochd: a checkout of the
    # slopkit/epochd fork at the pin in nix/epochd.json. Needs network (and git
    # credentials for the internal GitLab) the first time.
    ${config.devenv.root}/scripts/epochd.sh
    echo "slopkit/jetlag dev shell"
  '';
}
