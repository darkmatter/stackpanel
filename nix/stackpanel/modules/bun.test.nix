# ==============================================================================
# bun.test.nix
#
# Unit tests for the bun module packaging behavior. Basically, we previously
# used writeBunApplication, which copies and builds from source rather than
# deploying an artifact. This was incredibly slow. This test ensures that
# we use the hook instead, and build an artifact to deploy.
# Run with: nix eval --impure -f nix/stackpanel/modules/bun.test.nix
# ==============================================================================
let
  # @impure — `getFlake` on a string path and `currentSystem` both require
  # --impure. This is a unit-test harness invoked manually as
  # `nix eval --impure -f nix/stackpanel/modules/bun.test.nix`, so impurity is
  # acceptable here; production evaluation does not load this file.
  flake = builtins.getFlake (toString ../../..); # @impure
  lib = import ../../flake/module-lib.nix flake.inputs.nixpkgs.lib;
  schema = import ./bun/schema.nix { inherit lib; };
  inherit (builtins) currentSystem; # @impure
  webPkg = flake.packages.${currentSystem}.web;
  installPhase = webPkg.drvAttrs.installPhase or "";
  nativeBuildInputs = webPkg.drvAttrs.nativeBuildInputs or [ ];

  testOutputDirField = {
    name = "output-dir-field";
    passed = schema.fields ? outputDir && (schema.fields.outputDir.default or null) == ".output";
    fieldNames = builtins.attrNames schema.fields;
    outputDirDefault = schema.fields.outputDir.default or null;
  };

  testUsesHookBackedDerivation = {
    name = "uses-hook-backed-derivation";
    passed = builtins.any (
      input: builtins.match ".*bun2nix-hook" (toString input) != null
    ) nativeBuildInputs;
    inherit nativeBuildInputs;
  };

  testInstallPhaseOnlyCopiesBuildOutput = {
    name = "install-phase-copies-build-output";
    passed =
      builtins.match ".*cp -R .*\\.output/\\. .*\\$out/\\.output/.*" installPhase != null
      && builtins.match ".*cp -r \\./\\..*" installPhase == null;
    inherit installPhase;
  };

  testInstallRunsOfflineFromLockfile = {
    name = "install-runs-offline-from-lockfile";
    passed =
      let
        flags = webPkg.drvAttrs.bunInstallFlags or [ ];
      in
      builtins.elem "--offline" flags && builtins.elem "--frozen-lockfile" flags;
    bunInstallFlags = webPkg.drvAttrs.bunInstallFlags or [ ];
  };

  testWorkspaceLifecycleScriptsAreStripped = {
    name = "workspace-lifecycle-scripts-are-stripped";
    passed =
      let
        patchScript = webPkg.drvAttrs.postPatch or "";
      in
      builtins.match ".*preinstall.*postinstall.*prepare.*" patchScript != null;
    postPatch = webPkg.drvAttrs.postPatch or "";
  };

  # Use two small real lockfiles from the pinned bun2nix templates, not the
  # repository's full cache. Comparing drvPaths does not build or fetch them.
  pkgs = import flake.inputs.nixpkgs { system = currentSystem; overlays = flake.lib.requiredOverlays; };
  templates = flake.inputs.bun2nix.outPath + "/templates";
  workspaceArgs = {
    bunNix = templates + "/catalog/bun.nix";
    useFakeNode = false;
    # Present only in the catalog lock: invalid if forwarded to the default app.
    overrides."is-odd@3.0.1" = source: source;
  };
  appArgs.bunNix = templates + "/default/bun.nix";
  cache = pkgs.bun2nix.fetchBunDeps;
  workspaceCache = cache workspaceArgs;
  appCache = cache appArgs;
  evaluate = extra: (lib.evalModules {
    specialArgs = {
      inherit lib pkgs;
      inputs = { };
      self.outPath = templates;
      localFlake = null;
      isGlobalEval = false;
    };
    modules = [
      ../.
      {
        stackpanel.apps = {
          first = { path = "catalog/packages/app"; bun.enable = true; };
          second = { path = "catalog/packages/lib"; bun.enable = true; };
          independent = { path = "default"; bun.enable = true; };
        };
      }
      { stackpanel = extra; }
    ];
  }).config.stackpanel;
  tuned = evaluate {
    bun = { fetchBunDeps = workspaceArgs; bunInstallFlags = [ "--ignore-scripts" ]; };
    apps.second.bun.bunInstallFlags = [ ];
  };
  shared = tuned.appBuildProviders.bun;
  withOverrides = (evaluate {
    bun.bunDeps = workspaceCache;
    apps.first.bun.bunDeps = appCache;
    apps.second.bun.fetchBunDeps = appArgs // { patchShebangs = false; };
  }).appBuildProviders.bun;
  defaults = (evaluate { }).appBuildProviders.bun.first;
  manifestOps = tuned.files.entries."catalog/packages/app/package.json".ops;
  computedBun = bun: (evaluate { inherit bun; }).modulesComputedAll.bun;
  defaultModule = computedBun { };
  defaultSettings = { install.enable = true; bunInstallFlags = null; };

  allTests = [
    testOutputDirField
    testUsesHookBackedDerivation
    testInstallPhaseOnlyCopiesBuildOutput
    testInstallRunsOfflineFromLockfile
    testWorkspaceLifecycleScriptsAreStripped
    {
      name = "workspace-module-settings-schema";
      passed = defaultModule.configPath == "bun"
        && builtins.attrNames (builtins.fromJSON defaultModule.configSchema).properties == [ "bunInstallFlags" "install" ];
    }
    {
      name = "workspace-module-default-settings";
      passed = defaultModule.settings == defaultSettings;
    }
    {
      name = "workspace-module-overridden-settings";
      passed = (computedBun { install.enable = false; bunInstallFlags = [ "--ignore-scripts" ]; }).settings
        == { install.enable = false; bunInstallFlags = [ "--ignore-scripts" ]; }
        && (computedBun { bunInstallFlags = [ ]; }).settings == (defaultSettings // { bunInstallFlags = [ ]; });
    }
    {
      name = "workspace-module-serialization-keeps-caches-lazy";
      passed = (builtins.fromJSON (builtins.toJSON (computedBun {
        bunDeps = throw "bunDeps forced";
        fetchBunDeps = throw "fetchBunDeps forced";
      }))).settings == defaultSettings;
    }
    {
      name = "workspace-layout-apps-share-the-selected-cache";
      passed = shared.first.bunDeps.drvPath == workspaceCache.drvPath
        && shared.first.bunDeps.drvPath == shared.second.bunDeps.drvPath;
    }
    {
      name = "app-cache-and-app-fetch-override-a-workspace-cache";
      passed = withOverrides.first.bunDeps.drvPath == appCache.drvPath
        && withOverrides.second.bunDeps.drvPath == (cache (appArgs // { patchShebangs = false; })).drvPath
        && appCache.drvPath != workspaceCache.drvPath;
    }
    {
      name = "app-local-lock-inherits-fetch-flags-but-not-workspace-lock-or-overrides";
      passed = shared.independent.bunDeps.drvPath == (cache (appArgs // { useFakeNode = false; })).drvPath
        && shared.independent.bunDeps.drvPath != appCache.drvPath;
    }
    {
      name = "install-flags-replace-platform-then-workspace-defaults-even-when-empty";
      passed = defaults.bunInstallFlags == ([ "--linker=isolated" ]
        ++ lib.optional pkgs.stdenv.hostPlatform.isDarwin "--backend=symlink"
        ++ [ "--frozen-lockfile" "--offline" ])
        && shared.first.bunInstallFlags == [ "--ignore-scripts" ] && shared.second.bunInstallFlags == [ ];
    }
    {
      name = "generated-manifest-regenerates-bun-nix-on-postinstall";
      passed = builtins.any (op: op.op == "set" && op.path == [ "scripts" "postinstall" ]
        && op.value == "bun2nix -o bun.nix") manifestOps;
    }
  ];

  passedTests = builtins.filter (t: t.passed) allTests;
  failedTests = builtins.filter (t: !t.passed) allTests;
in
{
  total = builtins.length allTests;
  passed = builtins.length passedTests;
  failed = builtins.length failedTests;
  allPassed = builtins.length failedTests == 0;
  results = map (t: {
    inherit (t) name;
    inherit (t) passed;
  }) allTests;
  failedDetails = failedTests;
}
