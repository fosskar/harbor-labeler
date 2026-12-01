{
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
    nixbot = {
      url = "github:Mic92/nixbot";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs =
    {
      self,
      nixpkgs,
      nixbot,
      ...
    }:
    let
      inherit (nixpkgs) lib;
      eachSystem =
        f: lib.genAttrs [ "x86_64-linux" "aarch64-linux" ] (system: f nixpkgs.legacyPackages.${system});

      treefmt = eachSystem (pkgs: pkgs.treefmt.withConfig ./nix/treefmt.nix);
    in
    {
      # Build executables. See https://nixos.org/manual/nixpkgs/stable/#sec-language-go
      packages = eachSystem (pkgs: rec {
        default = pkgs.callPackage ./nix/package.nix { src = self.outPath; };
        image = pkgs.callPackage ./nix/image.nix { harbor-labeler = default; };
      });

      devShells = eachSystem (pkgs: {
        default = pkgs.callPackage ./nix/devshell.nix { };
      });

      formatter = treefmt;

      checks = eachSystem (pkgs: {
        formatting = treefmt.${pkgs.stdenv.hostPlatform.system}.check self;
        # surface the package (buildGoModule check phase runs go tests) and
        # image in `nix flake check` so nixbot builds them on every push
        inherit (self.packages.${pkgs.stdenv.hostPlatform.system}) default image;
        chart = pkgs.runCommand "helm-lint" { nativeBuildInputs = [ pkgs.kubernetes-helm ]; } ''
          helm lint ${self.outPath}/chart --strict
          helm template test ${self.outPath}/chart > /dev/null
          rendered=$TMPDIR/envfrom.yaml
          helm template envfrom ${self.outPath}/chart \
            --show-only templates/cronjob.yaml \
            --set-string harborLabeler.env.HARBOR_URL=https://harbor.example.com,harborLabeler.env.CLUSTER_NAME=test \
            --set 'harborLabeler.envFrom[0].secretRef.name=harbor-labeler-credentials' \
            > "$rendered"
          if grep -Eq 'name: (HARBOR_USERNAME|HARBOR_PASSWORD)$' "$rendered"; then
            echo "envFrom credentials rendered as explicit env entries" >&2
            exit 1
          fi
          grep -q 'name: harbor-labeler-credentials$' "$rendered"
          touch $out
        '';
      });

      # nixbot scheduled effects
      herculesCI = import ./nix/effects.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        inherit nixbot;
      };
    };
}
