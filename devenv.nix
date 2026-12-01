{ pkgs, ... }:
{
  # Jetlag wraps epochd (Go) and adds slopkit packaging.
  languages.go.enable = true;
  languages.rust.enable = true;

  packages = with pkgs; [
    curl
    git
    jq
  ];

  enterShell = ''
    echo "slopkit/jetlag dev shell"
  '';
}
