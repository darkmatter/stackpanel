{ pkgs, lib }:
let
  optionTests = import ../../core/options/hooks.test.nix { inherit pkgs; };
  evalModule = specialArgs: modules: lib.evalModules {
    specialArgs = {
      inherit pkgs lib;
      inputs = { };
      self.outPath = ../..;
      localFlake = null;
      isGlobalEval = false;
    } // specialArgs;
    modules = [ ../.. { stackpanel = { enable = true; name = "hook-tests"; }; } ] ++ modules;
  };
  evaluate = specialArgs: modules: (evalModule specialArgs modules).config.stackpanel;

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
  poisonedModule.stackpanel = {
    apps.web = {
      path = "apps/web";
      bun = {
        enable = true;
        bunDeps = throw "forced app bunDeps";
        fetchBunDeps = throw "forced app fetchBunDeps";
      };
    };
    bun = {
      bunDeps = throw "forced bunDeps";
      fetchBunDeps = throw "forced fetchBunDeps";
    };
    hooks.deploy.inspect.exec = "true";
    motd.features = [ "Visible project feature" ];
    cli.enable = false;
    process-compose.enable = false;
  };
  poisonedBun = evaluate { } [ poisonedModule ];
  poisonedGlobal = evaluate { isGlobalEval = true; } [ poisonedModule ];
  json = value: builtins.fromJSON (builtins.unsafeDiscardStringContext (builtins.toJSON value));
  deployProjection = input: {
    apps = builtins.mapAttrs (_: app: { deployment = { enable = app.deployment.enable or false; }; }) (input.apps or { });
    deployBackends = input.deployBackends or { };
    hooks = builtins.filter (h: h.command == "deploy") (input.hooksList or [ ]);
    deployment = {
      machines = input.deployment.machines or { };
      flakeOutputs = input.deployment.flakeOutputs or { };
    };
  };
  bunProjection = sp: let
    public = json (serialize.projectState sp);
    trusted = json (serialize.projectConfig sp);
    deploy = json (deployProjection sp);
    noCacheKeys = attrs: !(attrs ? bunDeps || attrs ? fetchBunDeps);
  in {
    publicApp = public.apps.web.bun.enable;
    trustedApp = trusted.apps.web.bun.enable;
    hidden = noCacheKeys trusted.bun && noCacheKeys trusted.apps.web.bun;
    # Go registers a bare top-level build registry. Its app and language
    # settings are ordinary configuration, unlike the recursive cache keys.
    goSettings = !(trusted ? go) && trusted.apps.web.go.enable == sp.apps.web.go.enable
      && trusted.languages.go.enable == sp.languages.go.enable;
    visibleMotd = builtins.elem "Visible project feature" (json sp.motd.features);
    hasDeployApp = deploy.apps ? web;
    deployHooks = map (h: h.id) deploy.hooks;
    hasUpdate = builtins.any (h: h.id == "update:bun-install") (json sp.hooksList);
  };
  expectedProjection = {
    publicApp = true; trustedApp = true; hidden = true; goSettings = true; visibleMotd = true; hasDeployApp = true;
  };
  # abort, unlike throw, cannot be swallowed by tryEval: even probing this
  # user-declared key while filtering a list of records is a test failure.
  lazyInput = let opaque = abort "serializer touched a declared lazy key"; in {
    lazyNamespaces = [ "go" "**.privateBuild" "**.type" ];
    go = opaque;
    privateBuild = opaque;
    records = [ { go = "visible"; privateBuild = opaque; type = opaque; } ];
  };
  poisonedInfra = evaluate { } [ {
    stackpanel.cli.enable = false;
    # This project supplies no optional Prelude input for process-compose themes.
    stackpanel.process-compose.enable = false;
    stackpanel.infra = {
      enable = true;
      package.bunDeps = throw "forced infra package bunDeps";
      package.fetchBunDeps = throw "forced infra package fetchBunDeps";
      modules.demo = {
        name = "Demo";
        path = ../../integrations/infra/modules/cache/index.ts;
        bunDeps = throw "forced infra module bunDeps";
        fetchBunDeps = throw "forced infra module fetchBunDeps";
      };
    };
  } ];
  missingPath = ./. + "/does-not-exist-bun.nix";
  missingBunNix = evaluate { } [
    { stackpanel.apps.web = { path = "apps/web"; bun.enable = true; }; }
    { stackpanel.bun.fetchBunDeps = { bunNix = missingPath; overrides.foo = _: throw "forced overrides"; }; }
    { stackpanel.process-compose.enable = false; stackpanel.modules.process-compose.enable = false; }
  ];
  missingBunNixInput = { inherit (missingBunNix) apps bun lazyNamespaces hooksList; };
  missingHook = lib.findFirst (lib.hasInfix "# stackpanel-hook: bun-install")
    (throw "missing Bun shell hook") missingBunNix.devshell.hooks.main;
  bunDevshell = evaluate { } [
    { stackpanel.apps.web = { path = "apps/web"; bun.enable = true; }; }
    { stackpanel.process-compose.enable = false; stackpanel.modules.process-compose.enable = false; }
  ];
  bunMainHook = builtins.toString bunDevshell.devshell.hooks.main;
  doctorSync = lib.findFirst (h: h.id == "bun-bun-nix-in-sync") (throw "missing Bun doctor check") bunDevshell.doctorList;
  updateDrv = sp: (lib.findFirst (h: h.id == "update:bun-install") (throw "missing Bun update hook") sp.hooksList).scriptDrvPath;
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
  {
    name = "serialization: bare selectors only hide roots; recursive selectors skip keys before inspection at any depth";
    actual = map (project: let view = json (project lazyInput); in [ (view ? go) (view ? privateBuild) view.records ])
      [ serialize.filterSerializable serialize.projectConfig ];
    expected = lib.replicate 2 [ false false [ { go = "visible"; } ] ];
  }
  {
    name = "hooks: workspace and app caches stay lazy for both JSON views, update, deploy, MOTD and global eval";
    actual = map bunProjection [ poisonedBun poisonedGlobal ];
    expected = [
      (expectedProjection // { hasUpdate = true; deployHooks = [ "deploy:inspect" ]; })
      (expectedProjection // { hasUpdate = false; deployHooks = [ ]; })
    ];
  }
  {
    name = "infra: package and module caches stay out of project state, config and MOTD";
    actual = let
      state = json (serialize.projectState poisonedInfra);
      full = (json (serialize.projectConfig poisonedInfra)).infra;
    in [ state.infra.modules.demo.name full.modules.demo.name
      (full.package ? bunDeps || full.package ? fetchBunDeps)
      (full.modules.demo ? bunDeps || full.modules.demo ? fetchBunDeps)
      (builtins.elem "Infrastructure (alchemy)" (json poisonedInfra.motd.features)) ];
    expected = [ "Demo" "Demo" false false true ];
  }
  {
    name = "hooks: missing bun.nix does not force overrides or cache paths during projections or shell entry";
    actual =
      builtins.isString (builtins.toJSON (serialize.projectState missingBunNixInput))
      && builtins.isString (builtins.toJSON (serialize.projectConfig missingBunNixInput))
      && lib.hasInfix "bun.nix was not found" missingHook
      && lib.hasInfix (toString missingPath) missingHook
      && lib.hasInfix "bun2nix -o bun.nix" missingHook
      && !builtins.any (lib.hasSuffix "-stackpanel-bun-install.drv") (builtins.attrNames (builtins.getContext missingHook));
    expected = true;
  }
  {
    name = "hooks: install.offline is not a Bun option";
    actual = (evalModule { } [ ]).options.stackpanel.bun.install ? offline;
    expected = false;
  }
  {
    name = "hooks: Bun shell hook runs after write-files with a 120 second timeout";
    actual =
      (lib.hasInfix "# stackpanel-hook: write-files" (builtins.head (builtins.split "# stackpanel-hook: bun-install" bunMainHook)))
      && (lib.hasInfix "# stackpanel-hook: bun-install" bunMainHook)
      && (lib.hasInfix "# stackpanel-timeout: 120" bunMainHook);
    expected = true;
  }
  {
    name = "hooks: bun.nix sync doctor check is a read-only repo warning";
    actual = { inherit (doctorSync) scope fixCommand; inherit (bunDevshell.doctor.bun.bun-nix-in-sync) severity; };
    expected = { scope = "repo"; fixCommand = null; severity = "warning"; };
  }
  {
    name = "hooks: update installer derivation is independent of configured workspace and app caches";
    actual = updateDrv poisonedBun;
    expected = updateDrv bunDevshell;
  }
]
