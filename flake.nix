{
  description = "Alma native Linux desktop with ask-human and relay-only mobile access";

  inputs.nixpkgs.url = "github:nixos/nixpkgs/nixpkgs-unstable";

  outputs = { self, nixpkgs }:
    let
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system};
      components = import ./nix/components.nix {
        inherit pkgs;
        src = self.outPath;
      };
      alma = pkgs.callPackage ./nix/package.nix { inherit components; };
    in {
      packages.${system}.default = alma;
      checks.${system}.smoke = alma.tests.smoke;
    };
}
