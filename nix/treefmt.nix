{
  lib,
  pkgs,
  ...
}:
let
  statix-fix = pkgs.writeShellScriptBin "statix-fix" ''
    for file in "$@"; do
      ${lib.getExe pkgs.statix} fix "$file"
    done
  '';
in
{
  runtimeInputs = [
    pkgs.deadnix
    pkgs.go
    pkgs.mdformat
    pkgs.nixfmt-rs
    pkgs.yamlfmt
    statix-fix
  ];

  settings.formatter = {
    gofmt = {
      command = "gofmt";
      options = [ "-w" ];
      includes = [ "*.go" ];
      excludes = [ "vendor/*" ];
    };
    nixfmt = {
      command = "nixfmt";
      includes = [ "*.nix" ];
    };
    deadnix = {
      command = "deadnix";
      options = [ "--edit" ];
      includes = [ "*.nix" ];
    };
    statix = {
      command = "statix-fix";
      includes = [ "*.nix" ];
    };
    yamlfmt = {
      command = "yamlfmt";
      includes = [
        "*.yaml"
        "*.yml"
      ];
      # Helm templates are not valid YAML before rendering.
      excludes = [ "chart/templates/*" ];
    };
    mdformat = {
      command = "mdformat";
      includes = [ "*.md" ];
    };
  };
}
