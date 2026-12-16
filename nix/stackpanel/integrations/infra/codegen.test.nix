# ==============================================================================
# infra/codegen.test.nix
#
# Unit tests for infra package codegen.
# Run with: nix eval --impure --json -f nix/stackpanel/integrations/infra/codegen.test.nix
# ==============================================================================
let
  # Standalone harness: use the same pinned, overlaid packages as the flake.
  flake = builtins.getFlake (toString ../../../..);
  pkgs = import flake.inputs.nixpkgs {
    system = builtins.currentSystem;
    overlays = flake.lib.requiredOverlays;
  };
  inherit (pkgs) lib;

  evalModules =
    modules:
    lib.evalModules {
      modules = modules ++ [
        ../..
        {
          _module.args.pkgs = pkgs;
          stackpanel.name = "test";
          stackpanel.cli.enable = false;
          stackpanel.infra = {
            enable = true;
            output-dir = "packages/infra";
            package.name = "@stackpanel/infra";
          };
        }
      ];
      specialArgs = {
        inherit pkgs;
        lib = import ../../../flake/module-lib.nix lib;
        inherit (flake) inputs;
        self = flake;
        localFlake = flake;
        isGlobalEval = false;
      };
    };

  result = evalModules [ ];
  packageOps = result.config.stackpanel.files.entries."packages/infra/package.json".ops or [ ];

  testInfraPackageDoesNotExposeGenericDev =
    let
      hasAlchemyDev = lib.any (
        op:
        op.op == "set"
        &&
          op.path == [
            "scripts"
            "alchemy:dev"
          ]
        && op.value == "alchemy dev"
      ) packageOps;
      removesGenericDev = lib.any (
        op:
        op.op == "remove"
        &&
          op.path == [
            "scripts"
            "dev"
          ]
      ) packageOps;
    in
    {
      name = "infra-package-does-not-expose-generic-dev";
      passed = hasAlchemyDev && removesGenericDev;
      inherit hasAlchemyDev removesGenericDev packageOps;
    };

  serialize = import ../../lib/serialize.nix { inherit lib; };
  poisoned = evalModules [
    {
      stackpanel.infra.package = {
        bunDeps = throw "forced infra bunDeps";
        fetchBunDeps = throw "forced infra fetchBunDeps";
      };
    }
  ];
  poisonedConfig = poisoned.config.stackpanel;
  json = value: builtins.fromJSON (builtins.unsafeDiscardStringContext (builtins.toJSON value));
  poisonedState = json (serialize.projectState poisonedConfig);
  poisonedProjectConfig = json (serialize.projectConfig poisonedConfig);

  testInfraBunDepsOptions =
    let
      pkgOptions = poisonedConfig.infra.package;
    in
    {
      name = "infra-package-bun-deps-options";
      passed =
        (pkgOptions ? bunDeps)
        && (pkgOptions ? fetchBunDeps)
        && !(pkgOptions ? bun-nix);
      optionNames = builtins.attrNames pkgOptions;
    };

  testInfraCacheThunksStayLazy = {
    name = "infra-cache-thunks-stay-lazy";
    passed =
      builtins.elem "Infrastructure (alchemy)" (json poisonedConfig.motd.features)
      && poisonedState.infra.enable
      && poisonedProjectConfig.infra.package.name == "@stackpanel/infra"
      && !(poisonedProjectConfig.infra.package ? bunDeps)
      && !(poisonedProjectConfig.infra.package ? fetchBunDeps);
  };

  allTests = [
    testInfraPackageDoesNotExposeGenericDev
    testInfraBunDepsOptions
    testInfraCacheThunksStayLazy
  ];

  passedTests = lib.filter (t: t.passed) allTests;
  failedTests = lib.filter (t: !t.passed) allTests;
in
{
  total = lib.length allTests;
  passed = lib.length passedTests;
  failed = lib.length failedTests;
  allPassed = lib.length failedTests == 0;
  results = map (t: {
    inherit (t) name;
    inherit (t) passed;
  }) allTests;
  failedDetails = failedTests;
}
