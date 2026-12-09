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

          # envFrom credentials must not be duplicated as empty env entries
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

          # all three customCAs source variants must wire SSL_CERT_DIR and the expected volume
          for variant in configmap secret inline; do
            ca_out=$TMPDIR/ca-$variant.yaml
            case "$variant" in
              configmap)
                helm template test ${self.outPath}/chart \
                  --set harborLabeler.customCAs.enabled=true \
                  --set harborLabeler.customCAs.configMap=my-ca-cm > "$ca_out"
                grep -q 'name: my-ca-cm$' "$ca_out"
                ;;
              secret)
                helm template test ${self.outPath}/chart \
                  --set harborLabeler.customCAs.enabled=true \
                  --set harborLabeler.customCAs.secret=my-ca-secret > "$ca_out"
                grep -q 'secretName: my-ca-secret$' "$ca_out"
                ;;
              inline)
                helm template test ${self.outPath}/chart \
                  --set harborLabeler.customCAs.enabled=true \
                  --set 'harborLabeler.customCAs.certificates.ca\.crt=DUMMY' > "$ca_out"
                grep -q 'kind: ConfigMap$' "$ca_out"
                grep -q 'name: test-harbor-labeler-ca-certs$' "$ca_out"
                ;;
            esac
            grep -q 'name: SSL_CERT_DIR$' "$ca_out"
            grep -q 'mountPath: /etc/ssl/certs/custom$' "$ca_out"
          done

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
