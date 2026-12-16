{ pkgs, lib }:
let
  optionTests = import ../../core/options/hooks.test.nix { inherit pkgs; };
  evaluate = specialArgs: modules: (lib.evalModules {
    specialArgs = {
      inherit pkgs lib;
      inputs = { };
      self.outPath = ../..;
      localFlake = null;
      isGlobalEval = false;
    } // specialArgs;
    modules = [ ../.. { stackpanel = { enable = true; name = "hook-tests"; }; } ] ++ modules;
  }).config.stackpanel;

  fileBody = "hello --version";
  sources = evaluate { } [ {
    stackpanel.scripts.reusable.exec = "echo reusable";
    stackpanel.hooks.deploy = {
      file = {
        path = builtins.toFile "hook-input.sh" fileBody;
        runtimeInputs = [ pkgs.hello ];
        timeout = 0;
        continueOnError = true;
        workingDir = "apps/web";
        when.fileExists = [ "package.json" "bun.lock" ];
      };
      package.scriptPackage = pkgs.hello;
      ref.scriptRef = "reusable";
    };
  } ];
  sourceHooks = lib.listToAttrs (map (h: lib.nameValuePair h.name h) sources.hooksList);
  executable = drv: [ (lib.getExe drv) (builtins.toString drv.drvPath) ];
  filePackage = pkgs.writeShellApplication {
    name = "hook-deploy-file";
    text = fileBody;
    runtimeInputs = [ pkgs.hello ];
  };

  serialize = import ../../lib/serialize.nix { inherit lib; };
  project = projection: builtins.fromJSON (builtins.unsafeDiscardStringContext (
    builtins.toJSON (projection { inherit (sources) hooks hooksList; })
  ));

  global = evaluate { pkgs = throw "global hooks forced pkgs"; isGlobalEval = true; } [
    ({ lib, ... }@args: lib.stackpanel.mkModule {
      name = "hook-provider";
      meta.name = "Hook provider";
      defaultEnable = true;
      config = _: { stackpanel.hooks.update.provided.exec = "echo provided"; };
    } args)
    { stackpanel.hooks.deploy.project.scriptPackage = throw "global hooks forced a package"; }
  ];

  bun = extra: builtins.filter (h: h.id == "update:bun-install") (evaluate { } [
    { stackpanel.apps.web = { path = "apps/web"; bun.enable = true; }; }
    extra
  ]).hooksList;
  jsHook = directory: jsInstalls: builtins.head (bun {
    options.stackpanel.languages.javascript = lib.mkOption { type = lib.types.attrs; };
    config.stackpanel = {
      modules.javascript.enable = true;
      languages.javascript = { inherit directory; bun.install.enable = jsInstalls; };
    };
  });
  manifestGuard = hook: { inherit (hook) workingDir; inherit (hook.when) fileExists; };
in
map (t: { inherit (t) name; actual = t.passed; expected = true; }) optionTests.results
++ [
  {
    name = "hooks: path source preserves contents and runtime inputs; package and named script reuse their executable";
    actual = map (name: let h = sourceHooks.${name}; in [ h.scriptPath h.scriptDrvPath ]) [ "file" "package" "ref" ];
    expected = map executable [ filePackage pkgs.hello sources.scriptsConfig.packages.reusable ];
  }
  {
    name = "hooks: CLI receives nondefault execution settings";
    actual = { inherit (sourceHooks.file) timeout continueOnError workingDir when; };
    expected = {
      timeout = 0;
      continueOnError = true;
      workingDir = "apps/web";
      when.fileExists = [ "package.json" "bun.lock" ];
    };
  }
  {
    name = "hooks: both JSON views expose executable descriptors, not raw hook definitions";
    actual = map (projection: let view = project projection; in [ view.hooksList (view ? hooks) ]) [
      serialize.projectState serialize.projectConfig
    ];
    expected = lib.replicate 2 [ sources.hooksList false ];
  }
  {
    name = "hooks: global eval strips module hooks and never compiles project hooks";
    actual = [ global.hooks.update global.hooksList ];
    expected = [ { } [ ] ];
  }
  {
    name = "hooks: Bun apps register a post-update root workspace install";
    actual = map (h: { inherit (h) module description phase priority workingDir when; }) (bun { });
    expected = [ {
      module = "bun";
      description = "Install workspace dependencies with Bun";
      phase = "post";
      priority = 100;
      workingDir = null;
      when.fileExists = [ "package.json" ];
    } ];
  }
  {
    name = "hooks: explicit Bun hook enable wins over bun.install.enable in both directions";
    actual = map (extra: bun { stackpanel = extra; } != [ ]) [
      { bun.install.enable = false; }
      { bun.install.enable = false; hooks.update.bun-install.enable = true; }
      { hooks.update.bun-install.enable = false; }
    ];
    expected = [ false true false ];
  }
  {
    name = "hooks: JS-managed shell installs still register an update hook in the selected workspace";
    actual = manifestGuard (jsHook "frontend" true);
    expected = { workingDir = "frontend"; fileExists = [ "package.json" ]; };
  }
  {
    name = "hooks: absolute and parent-segment Bun workspaces check their manifest in the installer";
    actual = map (dir: manifestGuard (jsHook dir true)) [ "/tmp/external-js" "apps/../other js" ];
    expected = lib.replicate 2 { workingDir = null; fileExists = [ ]; };
  }
  {
    name = "hooks: switching checksum ownership changes the executable for the same Bun workspace";
    actual = (jsHook "frontend" true).scriptPath != (jsHook "frontend" false).scriptPath;
    expected = true;
  }
]
