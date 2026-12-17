# ==============================================================================
# module.nix - Bun Module Implementation
#
# Provides Bun/TypeScript application support using bun2nix for hermetic Nix
# packaging and devshell tooling.
#
# Features:
#   - bun2nix CLI in devshell  (converts bun.lock → bun.nix for Nix builds)
#   - Generated package.json   (opt-in via generateFiles; uses json-ops so
#                                existing user content is never stomped)
#   - Hermetic app packaging   (bun2nix.hook pre-populates node_modules from
#                                the Nix store; no network during nix build)
#   - run-<app> / test-<app>   devshell scripts for common workflows
#   - Health checks            bun version, bun2nix availability, bun.nix presence
#
# Two source layouts are supported:
#
#   Per-app:   apps/<name>/bun.nix exists → src = apps/<name>/, build in "."
#   Workspace: only root bun.nix exists   → src = repo root,  build in app subdir
#
# Generated package.json entries use type="json-ops" (applied by preflight) so
# that unrelated user-owned fields are preserved across regeneration.
#
# appBuildProviders.bun.<name> is a lazy build output. Do not put built apps
# in modulePackages, the devshell, or project metadata: forcing fetchBunDeps
# can instantiate thousands of FODs for a single workspace lockfile.
#
# App definition example:
#   stackpanel.apps.my-app = {
#     path = "apps/web";
#     bun = {
#       enable = true;
#       buildPhase = "bun run build";
#       startScript = "node .output/server/index.mjs";
#       generateFiles = true;  # writes package.json on shell entry
#     };
#   };
#
# See: https://nix-community.github.io/bun2nix/building-packages/hook.html
# ==============================================================================
{
  lib,
  config,
  pkgs,
  self,
  ...
}@args:
let
  meta = import ./meta.nix;
  sp = config.stackpanel;
  bunPkg = sp.bun.package;
  js = sp.languages.javascript or { };
  # When installed, the optional JavaScript pack can manage Bun installs for
  # its workspace. Never run both shell hooks against the same directory.
  jsManagesInstall = (sp.modules.javascript.enable or false) && (js.bun.install.enable or false);
  workspaceDir = js.directory or ".";
  absoluteWorkspace = lib.hasPrefix "/" workspaceDir;
  # CLI workingDir accepts only project-relative paths without parent segments.
  needsWorkspaceCd = absoluteWorkspace || builtins.elem ".." (lib.splitString "/" workspaceDir);
  moduleEnabled = sp.enable && sp.modules.${meta.id}.enable;
  repoRoot = self.outPath;
  workspaceBunNixPath =
    if absoluteWorkspace then
      null
    else if builtins.elem workspaceDir [ "." "" ] then
      repoRoot + "/bun.nix"
    else
      repoRoot + "/${workspaceDir}/bun.nix";
  defaultNixInstallFlags =
    if pkgs.stdenv.hostPlatform.isDarwin then
      [
        "--linker=isolated"
        "--backend=symlink"
        "--frozen-lockfile"
        "--offline"
      ]
    else
      [
        "--linker=isolated"
        "--frozen-lockfile"
        "--offline"
      ];
  bunNixExists = path: path != null && builtins.pathExists path;
  resolveFetchArgs = defaultBunNix: rawArgs: rawArgs // { bunNix = rawArgs.bunNix or defaultBunNix; };
  workspaceFetchArgs =
    if sp.bun.fetchBunDeps == null then null else resolveFetchArgs workspaceBunNixPath sp.bun.fetchBunDeps;
  workspaceBunDeps =
    if sp.bun.bunDeps != null then
      sp.bun.bunDeps
    else if sp.bun.fetchBunDeps != null then
      if bunNixExists workspaceFetchArgs.bunNix then
        pkgs.bun2nix.fetchBunDeps workspaceFetchArgs
      else
        null
    else
      null;
  defaultWorkspaceBunDeps = pkgs.bun2nix.fetchBunDeps { bunNix = repoRoot + "/bun.nix"; };
  bunCacheDir = if workspaceBunDeps == null then null else "${workspaceBunDeps}/share/bun-cache";
  missingBunNix =
    sp.bun.bunDeps == null && workspaceFetchArgs != null && !bunNixExists workspaceFetchArgs.bunNix;
  binaryNameFor = name: bun: if bun.binaryName == null then name else bun.binaryName;

  # Share the same field definitions with the Studio runtime panel.
  bunSchema = import ./schema.nix { inherit lib; };
  inherit (lib.stackpanel) spField;

  # NPM scope prefix for workspace dependencies (e.g. "stackpanel" → "@stackpanel").
  # Falls back to project name when project.repo is not set.
  prefix = sp.project.repo or sp.name;

  # Portless integration: when enabled, the dev script routes traffic through the
  # portless reverse proxy instead of listening on a fixed port.
  portlessCfg = config.stackpanel.portless or { enable = false; };

  # ---------------------------------------------------------------------------
  # App filtering
  # ---------------------------------------------------------------------------

  # Only apps that opt in via `bun.enable = true` participate in this module.
  bunApps = lib.filterAttrs (_: app: app.bun.enable or false) sp.apps;
  hasBunApps = bunApps != { };

  # ---------------------------------------------------------------------------
  # mkBunPackage — hermetic Nix derivation for a single Bun app
  # ---------------------------------------------------------------------------
  # Build pipeline:
  #   1. bun2nix.hook (nativeBuildInput) copies pre-fetched node_modules from
  #      bunDeps (a fixed-output derivation) into the sandbox — no network needed.
  #   2. postPatch strips lifecycle scripts from all workspace package.json files
  #      so that `bun install` doesn't try to run network-dependent postinstalls.
  #   3. buildPhase runs the app's configured build command.
  #   4. installPhase copies only the build artifact ($outputDir) into $out and
  #      writes a thin bash wrapper at $out/bin/<name> that sets PATH/env and
  #      delegates to startScript.
  #
  # ⚠ fetchBunDeps eagerly instantiates every package listed in bun.nix as a
  #   separate FOD. For large lockfiles (thousands of packages) this writes many
  #   .drv files. Keep the result behind its appBuildProviders entry.
  mkBunPackage =
    name: app:
    let
      bunCfg = app.bun;
      appPath = app.path;
      binaryName = binaryNameFor name bunCfg;

      # repoRoot resolves to the flake's store path at eval time (not the working
      # directory). In a Nix flake, relative paths in .nix files are anchored to
      # the file's location in the store copy of the source tree.
      repoRoot = self.outPath;

      # ---------------------------------------------------------------------------
      # Layout selection: per-app vs. workspace
      # ---------------------------------------------------------------------------
      # Per-app:   apps/<name>/bun.nix present
      #            src = app directory; bun.lock covers only that app's deps;
      #            buildRoot = "."; artifact is at outputDir within the app.
      # Workspace: root bun.nix only
      #            src = entire repo root; bun.lock is the monorepo-level lockfile;
      #            buildRoot = appPath; artifact is at appPath/outputDir.
      hasPerAppBunNix = builtins.pathExists (repoRoot + "/${appPath}/bun.nix");
      layout =
        if hasPerAppBunNix then
          {
            src = repoRoot + "/${appPath}";
            bunNixPath = repoRoot + "/${appPath}/bun.nix";
            buildRoot = ".";
            artifactSourcePath = bunCfg.outputDir;
          }
        else
          {
            src = repoRoot;
            bunNixPath = repoRoot + "/bun.nix";
            buildRoot = appPath;
            artifactSourcePath = "${appPath}/${bunCfg.outputDir}";
          };

      # Runtime PATH for the generated wrapper script.
      # nodejs is always included so `node` is available when startScript uses it.
      runtimePath = lib.makeBinPath (
        [
          pkgs.nodejs
          bunPkg
        ]
        ++ bunCfg.runtimeInputs
      );

      # Shell fragment that exports any statically-declared runtime env vars.
      # Interpolated directly into the wrapper heredoc by Nix.
      runtimeEnvExports = lib.concatStringsSep "\n" (
        lib.mapAttrsToList (key: value: "export ${key}=${lib.escapeShellArg value}") bunCfg.runtimeEnv
      );

      # Whether the wrapper script prepends or replaces PATH.
      pathExport =
        if bunCfg.inheritPath then
          ''export PATH="${runtimePath}:$PATH"''
        else
          ''export PATH="${runtimePath}"'';

      # An app cache replaces only this app's build; explicit app flags replace
      # workspace flags, which replace the platform defaults.
      bunInstallFlags =
        if bunCfg.bunInstallFlags != null then
          bunCfg.bunInstallFlags
        else if sp.bun.bunInstallFlags != null then
          sp.bun.bunInstallFlags
        else
          defaultNixInstallFlags;
      resolvedBunDeps =
        if bunCfg.bunDeps != null then
          bunCfg.bunDeps
        else if bunCfg.fetchBunDeps != null then
          pkgs.bun2nix.fetchBunDeps (resolveFetchArgs layout.bunNixPath bunCfg.fetchBunDeps)
        else if !hasPerAppBunNix then
          if sp.bun.bunDeps != null || sp.bun.fetchBunDeps != null then
            if workspaceBunDeps != null then
              workspaceBunDeps
            else
              throw "workspace bun.nix is missing; run 'bun2nix -o bun.nix' and 'git add bun.nix'"
          else
            defaultWorkspaceBunDeps
        else if sp.bun.fetchBunDeps != null then
          pkgs.bun2nix.fetchBunDeps (
            (builtins.removeAttrs sp.bun.fetchBunDeps [ "bunNix" "overrides" ]) // { bunNix = layout.bunNixPath; }
          )
        else
          pkgs.bun2nix.fetchBunDeps { bunNix = layout.bunNixPath; };
    in
    pkgs.stdenv.mkDerivation {
      pname = binaryName;
      inherit (bunCfg) version;
      inherit (layout) src;
      meta.mainProgram = binaryName;

      # bun2nix.hook sets up the node_modules cache from bunDeps before the
      # build starts. jq is used in postPatch; makeWrapper wraps the output.
      nativeBuildInputs = [
        bunPkg
        pkgs.bun2nix.hook
        pkgs.jq
        pkgs.makeWrapper
      ];

      # Pre-fetched dependency cache. fetchBunDeps reads bun.nix and creates a
      # symlink farm of all packages in the Nix store — no downloads at build time.
      bunDeps = resolvedBunDeps;
      inherit bunInstallFlags;

      # Skip lifecycle scripts (preinstall/postinstall/prepare) that the Nix
      # sandbox can't execute — they often require network or platform tools.
      dontRunLifecycleScripts = true;

      # Strip lifecycle scripts from every workspace package.json so that bun
      # install doesn't attempt to run them when populating node_modules.
      # This must happen before the bun2nix.hook install phase.
      postPatch = ''
        for manifest in \
            apps/*/package.json \
            packages/*/package.json \
            packages/ui/*/package.json \
            packages/gen/*/package.json; do
          [[ -f "$manifest" ]] || continue
          tmp="$(mktemp)"
          ${lib.getExe pkgs.jq} '
            if .scripts? then
              .scripts |= with_entries(
                select(
                  .key != "preinstall"
                  and .key != "install"
                  and .key != "postinstall"
                  and .key != "prepare"
                )
              )
            else . end
          ' "$manifest" > "$tmp"
          mv "$tmp" "$manifest"
        done
      '';

      buildPhase = ''
        runHook preBuild
        # Run the build command in a subshell so `cd` doesn't affect later phases.
        (
          cd ${lib.escapeShellArg layout.buildRoot}
          ${bunCfg.buildPhase}
        )
        runHook postBuild
      '';

      installPhase = ''
        runHook preInstall

        if [[ ! -d ${lib.escapeShellArg layout.artifactSourcePath} ]]; then
          echo "Expected build artifact directory not found: ${layout.artifactSourcePath}" >&2
          exit 1
        fi

        # Copy only the build artifact — not the full source tree.
        mkdir -p "$out/bin" "$out/${bunCfg.outputDir}"
        cp -R ${lib.escapeShellArg layout.artifactSourcePath}/. "$out/${bunCfg.outputDir}/"

        # Write a thin launcher that sets up the runtime environment and delegates
        # to startScript. Using a heredoc keeps the Nix string escaping clean;
        # ''${...} here is Nix interpolation (resolved at eval time, not at runtime).
        cat > "$out/bin/${binaryName}" <<WRAPPER
        #!/usr/bin/env bash
        set -euo pipefail
        ${runtimeEnvExports}
        ${pathExport}
        cd "$out"
        exec ${bunCfg.startScript} "\$@"
        WRAPPER
        chmod +x "$out/bin/${binaryName}"

        runHook postInstall
      '';
    };

  # ---------------------------------------------------------------------------
  # generatePackageJson — package.json content for a Bun app
  # ---------------------------------------------------------------------------
  # This attrset is later converted to json-ops by flattenJsonSetOps, so it
  # patches the app's package.json rather than replacing it wholesale.
  generatePackageJson =
    name: app:
    let
      bunCfg = app.bun;
      # When portless is active and the app has a domain, wrap the dev command in
      # the portless proxy so that HTTPS termination happens automatically.
      usePortless = portlessCfg.enable && (app.domain or null) != null;
      appPort = sp.appsComputed.${name}.port;
      portlessName =
        let
          base = portlessCfg.project-name or sp.ports.project-name or "default";
        in
        if app.domain == "@" || app.domain == "" then base else "${app.domain}.${base}";
      devScript =
        if usePortless then
          "portless ${portlessName} --app-port ${toString appPort} bun run --hot ${bunCfg.mainPackage}"
        else
          "bun run --hot ${bunCfg.mainPackage}";
    in
    {
      inherit name;
      private = true;
      dependencies = {
        # Pulls in the @<scope>/scripts workspace package which provides
        # `check-devshell` (run in preinstall) and other shared helpers.
        "@${prefix}/scripts" = "workspace:*";
      };
      scripts = {
        # Ensures `bun install` is only run from inside the devshell.
        preinstall = "check-devshell";
        # Regenerates bun.nix after bun.lock changes so Nix builds stay in sync.
        postinstall = "bun2nix -o bun.nix";
        dev = devScript;
        build = bunCfg.buildPhase;
        start = bunCfg.startScript;
        test = "bun test";
      };
    };

  # ---------------------------------------------------------------------------
  # flattenJsonSetOps — convert a nested attrset into a list of json-ops
  # ---------------------------------------------------------------------------
  # Recursively walks `value`. When it reaches a leaf (non-attrset), it emits
  # a { op = "set"; path = [...segments]; value = leaf; } operation.
  #
  # Example:
  #   flattenJsonSetOps [] { scripts.dev = "bun run dev"; private = true; }
  #   →  [
  #        { op="set"; path=["scripts" "dev"]; value="bun run dev"; }
  #        { op="set"; path=["private"];       value=true; }
  #      ]
  #
  # This lets Stackpanel's preflight engine surgically patch individual JSON
  # keys rather than replacing the whole file, so user-added fields survive.
  flattenJsonSetOps =
    pathPrefix: value:
    if builtins.isAttrs value then
      lib.flatten (
        lib.mapAttrsToList (key: nested: flattenJsonSetOps (pathPrefix ++ [ key ]) nested) value
      )
    else
      [
        {
          op = "set";
          path = pathPrefix;
          inherit value;
        }
      ];

  # ---------------------------------------------------------------------------
  # mkGeneratedFileEntries — stackpanel.files entry for a single app
  # ---------------------------------------------------------------------------
  mkGeneratedFileEntries = name: app: {
    "${app.path}/package.json" = {
      module = meta.id;
      # json-ops patches the file in-place during preflight; the full file is
      # never replaced, so user-added keys (e.g. "engines", "license") survive.
      format = "json";
      writer = "paths";
      # On first adoption, back up the existing file to package.json.backup so
      # users can recover any content that doesn't map to a managed key.
      adopt = "backup";
      ops = flattenJsonSetOps [ ] (generatePackageJson name app);
      source = "bun";
      description = "Bun app package.json (scripts, dependencies, bun2nix postinstall)";
    };
  };
in
{
  # ===========================================================================
  # Options
  # ===========================================================================

  options.stackpanel.bun = {
    package = lib.mkOption {
      type = lib.types.package;
      default = js.bun.package or pkgs.bun;
      defaultText = lib.literalExpression "config.stackpanel.languages.javascript.bun.package or pkgs.bun";
      description = "Bun runtime used by the shell, package builder, and IDE.";
    };
    install.enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = "Install workspace dependencies on stack update and on shell entry when the lockfile or Bun version changes.";
    };
    bunDeps = lib.mkOption {
      type = lib.types.nullOr lib.types.package;
      default = null;
      description = "Ready-made pkgs.bun2nix.fetchBunDeps cache used by workspace app builds and the shell installer. Evaluation must stay lazy: this option is not read by configuration serialization.";
      example = lib.literalExpression "pkgs.bun2nix.fetchBunDeps { bunNix = ./bun.nix; }";
    };
    fetchBunDeps = lib.mkOption {
      type = lib.types.nullOr (lib.types.attrsOf lib.types.anything);
      default = null;
      description = "Open argument set for pkgs.bun2nix.fetchBunDeps. If bunNix is omitted, the workspace bun.nix is used. Like bunDeps, it is not read by configuration serialization.";
      example = lib.literalExpression "{ bunNix = ./bun.nix; useFakeNode = false; }";
    };
    bunInstallFlags = lib.mkOption {
      type = lib.types.nullOr (lib.types.listOf lib.types.str);
      default = null;
      description = "Replaces all default 'bun install' arguments. To retain the cached shell installer's safeguards, include --frozen-lockfile, --offline and --ignore-scripts along with the desired linker/backend. A plain install defaults to --save-text-lockfile (Bun 1.2+) or --yarn.";
      example = lib.literalExpression "[ \"--linker=isolated\" \"--offline\" ]";
    };
  };

  # ===========================================================================
  # Configuration
  # ===========================================================================
  config = lib.mkMerge [
    # -------------------------------------------------------------------------
    # Always-on: register the per-app `bun.*` option set.
    # -------------------------------------------------------------------------
    # This block is unconditional so that every app always has a valid
    # `app.bun` submodule regardless of whether any app has bun.enable = true.
    # The public fields are shared with the panel; runtimeInputs stays Nix-only.
    {
      stackpanel.lazyNamespaces = [ "**.bunDeps" "**.fetchBunDeps" ];
      stackpanel.appRuntimes.${meta.id} = {
        label = meta.name;
        inherit (meta) icon;
      };
      stackpanel.modules.${meta.id} = {
        configPath = "bun";
        configSchema = builtins.toJSON {
          type = "object";
          description = "Workspace Bun installer and packaging defaults. Nix-only cache options (package, bunDeps, fetchBunDeps) are configured in Nix.";
          additionalProperties = false;
          properties = {
            install = {
              type = "object";
              title = "Workspace Install";
              description = "Automatic workspace dependency installation settings.";
              additionalProperties = false;
              properties.enable = {
                type = "boolean";
                title = "Install on shell entry & stack update";
                description = "Install workspace dependencies on stack update and on shell entry when the lockfile or Bun version changes.";
                default = true;
              };
            };
            bunInstallFlags = {
              title = "Bun Install Flags";
              description = "Replaces all default 'bun install' arguments. Set to null to use platform defaults, or [] to pass no flags.";
              default = null;
              anyOf = [
                { type = "array"; items.type = "string"; }
                { type = "null"; }
              ];
            };
          };
        };
        enable = lib.mkDefault (sp.enable && hasBunApps);
        meta = {
          inherit (meta)
            name
            description
            icon
            category
            author
            version
            homepage
            ;
        };
        source.type = "builtin";
        inherit (meta) features tags priority;
        flakeInputs = meta.flakeInputs or [ ];
        healthcheckModule = meta.id;
      };

      stackpanel.appModules = [
        (
          {
            lib,
            config,
            name,
            ...
          }:
          {
            options.bun = lib.mkOption {
              type = lib.types.submodule {
                options = lib.mapAttrs (_: spField.asOption) bunSchema.fields // {
                  bunDeps = lib.mkOption {
                    type = lib.types.nullOr lib.types.package;
                    default = null;
                    description = "This app's ready-made pkgs.bun2nix.fetchBunDeps cache. Overrides the workspace cache for this app build only.";
                    example = lib.literalExpression "pkgs.bun2nix.fetchBunDeps { bunNix = ./bun.nix; }";
                  };
                  fetchBunDeps = lib.mkOption {
                    type = lib.types.nullOr (lib.types.attrsOf lib.types.anything);
                    default = null;
                    description = "This app's open argument set for pkgs.bun2nix.fetchBunDeps. If bunNix is omitted, the app layout's bun.nix is used.";
                    example = lib.literalExpression "{ bunNix = ./bun.nix; useFakeNode = false; }";
                  };
                  bunInstallFlags = lib.mkOption {
                    type = lib.types.nullOr (lib.types.listOf lib.types.str);
                    default = null;
                    description = "This app's 'bun install' arguments. Overrides the workspace flags, which override the platform defaults.";
                    example = lib.literalExpression "[ \"--linker=isolated\" \"--offline\" ]";
                  };
                  # Nix-only package references for the generated runtime wrapper.
                  runtimeInputs = lib.mkOption {
                    type = lib.types.listOf lib.types.package;
                    default = [ ];
                    description = ''
                      Additional Nix packages added to PATH for the generated Bun
                      runtime wrapper.

                      Use for native tools the app shells out to at runtime, for
                      example `pkgs.nodejs`, `pkgs.git`, or `pkgs.openssl`.
                    '';
                    example = lib.literalExpression "[ pkgs.nodejs pkgs.git ]";
                  };
                };
              };
              default = { };
              description = ''
                Bun-specific configuration for this app.

                Enables managed package.json generation, Bun build packaging,
                runtime env defaults, and optional runtime PATH inputs.
              '';
            };
            config.deployment.resolvedCommand = lib.mkIf (config.bun.enable && moduleEnabled) (
              lib.mkDefault (
                { pkgs, inputs, ... }:
                "${
                  inputs.self.packages.${pkgs.stdenv.hostPlatform.system}.${name}
                }/bin/${binaryNameFor name config.bun}"
              )
            );
          }
        )
      ];
    }

    # -------------------------------------------------------------------------
    # Conditional: activate devshell tooling only when bun apps are defined.
    # -------------------------------------------------------------------------
    (lib.mkIf (hasBunApps && moduleEnabled && !(args.isGlobalEval or false)) {
      # -----------------------------------------------------------------------
      # Packages
      # -----------------------------------------------------------------------
      stackpanel.appBuildProviders.${meta.id} = lib.mapAttrs mkBunPackage bunApps;

      # -----------------------------------------------------------------------
      # Devshell
      # -----------------------------------------------------------------------
      # bun2nix CLI: run `bun2nix` after `bun install` to regenerate bun.nix
      # whenever bun.lock changes.  The postinstall script in the generated
      # package.json invokes this automatically.
      stackpanel.modulePackages.${meta.id} = [
        bunPkg
        pkgs.bun2nix # Native bun2nix CLI (converts bun.lock -> bun.nix)
      ];

      stackpanel.hooks.update.bun-install = {
        enable = lib.mkDefault sp.bun.install.enable;
        module = meta.id;
        phase = "post";
        priority = 100;
        description = "Install workspace dependencies with Bun";
        workingDir = if needsWorkspaceCd || builtins.elem workspaceDir [ "." "" ] then null else workspaceDir;
        when.fileExists = lib.optional (!needsWorkspaceCd) "package.json";
        runtimeInputs = [ bunPkg pkgs.bun2nix pkgs.diffutils pkgs.coreutils ];
        exec =
          let
            root = lib.optionalString (!absoluteWorkspace) ''"''${STACKPANEL_ROOT:-$PWD}"/'';
          in
          lib.optionalString needsWorkspaceCd ''
            workspace=${root}${lib.escapeShellArg workspaceDir}
            [[ -d $workspace ]] || exit 0
            cd -- "$workspace"
          ''
          + import ./install-script.nix {
            inherit pkgs lib bunPkg;
            force = true;
            cacheMode = "env";
            writeChecksum = !jsManagesInstall;
            bunInstallFlags = sp.bun.bunInstallFlags;
            syncBunNix = true;
          };
      };

      stackpanel.devshell.hooks.main =
        if jsManagesInstall && sp.bun.fetchBunDeps != null then
          lib.warn "stackpanel.bun.fetchBunDeps is set, but the JavaScript pack also manages Bun installs. Disable languages.javascript.bun.install.enable so the Bun module's Nix-cached installer owns shell entry." (lib.mkAfter [ ])
        else
          lib.mkAfter (lib.optional (!jsManagesInstall) (import ./shell-hook.nix {
            inherit pkgs lib bunPkg workspaceDir bunCacheDir missingBunNix;
            inherit (sp.bun) install bunInstallFlags;
            missingBunNixPath =
              if workspaceFetchArgs.bunNix or null == null then "bun.nix" else toString workspaceFetchArgs.bunNix;
          }));

      stackpanel.ide.vscode.settings-modules = lib.optional sp.ide.vscode.enable {
        config."bun.runtime" = "${bunPkg}/bin/bun";
      };
      stackpanel.ide.zed.settings-modules = lib.optional sp.ide.zed.enable {
        config.file_types.JSONC = [ "bun.lock" ];
      };

      # -----------------------------------------------------------------------
      # File Generation - package.json with bun2nix postinstall
      # -----------------------------------------------------------------------
      # Only generated for apps with generateFiles = true (default). Each entry
      # uses json-ops so the file is patched in-place; user-added fields are
      # never overwritten. Materialized by `stack preflight run` on shell entry.
      stackpanel.files.entries = lib.mkMerge (
        lib.mapAttrsToList (
          name: app: lib.optionalAttrs app.bun.generateFiles (mkGeneratedFileEntries name app)
        ) bunApps
      );

      # -----------------------------------------------------------------------
      # Devshell Scripts
      # -----------------------------------------------------------------------
      stackpanel.scripts = lib.mkMerge (
        lib.mapAttrsToList (name: app: {
          "run-${name}" = {
            module = meta.id;
            exec = ''cd "$STACKPANEL_ROOT/${app.path}" && exec bun run ${app.bun.mainPackage} "$@"'';
            runtimeInputs = [ bunPkg ];
            description = "Run ${name} Bun app";
            args = [
              {
                name = "...";
                description = "Arguments passed to the bun script";
              }
            ];
          };
          "test-${name}" = {
            module = meta.id;
            exec = ''cd "$STACKPANEL_ROOT/${app.path}" && exec bun test "$@"'';
            runtimeInputs = [ bunPkg ];
            description = "Test ${name} Bun app";
            args = [
              {
                name = "...";
                description = "Arguments passed to bun test";
              }
            ];
          };
        }) bunApps
      );

      # -----------------------------------------------------------------------
      # Flake Checks (CI)
      # -----------------------------------------------------------------------
      stackpanel.doctor.${meta.id} = {
        displayName = meta.name;

        # build scope: certification checks, run by `nix flake check`
        eval = {
          scope = "build";
          description = "${meta.name} module evaluates correctly";
          required = true;
          derivation = pkgs.runCommand "${meta.id}-eval-check" { } ''
            echo "Bun module evaluates successfully"
            touch $out
          '';
        };
        packages = {
          scope = "build";
          description = "Bun runtime is present in the Nix store";
          required = true;
          derivation = pkgs.runCommand "${meta.id}-packages-check" { nativeBuildInputs = [ bunPkg ]; } ''
            bun --version
            touch $out
          '';
        };

        # runtime scope: probes shown in the UI and run by `stack doctor`
        bun-installed = {
          description = "Bun runtime is installed and accessible";
          script = ''
            command -v bun >/dev/null 2>&1 && bun --version
          '';
          severity = "critical";
          timeout = 5;
        };

        bun-version = {
          description = "Bun version is 1.2 or newer";
          script = ''
            version=$(bun --version 2>/dev/null)
            major=$(echo "$version" | cut -d. -f1)
            minor=$(echo "$version" | cut -d. -f2)
            [ "$major" -gt 1 ] || { [ "$major" -eq 1 ] && [ "$minor" -ge 2 ]; }
          '';
          severity = "warning";
          timeout = 5;
        };

        bun2nix-installed = {
          description = "bun2nix CLI is installed and accessible";
          script = ''
            command -v bun2nix >/dev/null 2>&1 && bun2nix --version
          '';
          severity = "warning";
          timeout = 5;
        };

        bun-nix-in-sync = {
          scope = "repo";
          severity = "warning";
          timeout = 15;
          runtimeInputs = [ pkgs.bun2nix pkgs.diffutils pkgs.coreutils ];
          description = "bun.nix is in sync with bun.lock";
          script =
            let
              workspace =
                if lib.hasPrefix "/" workspaceDir then
                  lib.escapeShellArg workspaceDir
                else
                  ''"''${STACKPANEL_ROOT:-$PWD}"/${lib.escapeShellArg workspaceDir}'';
            in
            ''
              workspace=${workspace}
              cd -- "$workspace"
              if [[ ! -f bun.lock ]]; then
                echo "bun.lock does not exist; bun.nix cannot be checked." >&2
                exit 1
              fi
              if [[ ! -f bun.nix ]]; then
                echo "bun.nix does not exist; run 'bun2nix -o bun.nix' and 'git add bun.nix', then 'direnv reload' or re-enter the devshell." >&2
                exit 1
              fi
              tmp=$(mktemp)
              trap '${pkgs.coreutils}/bin/rm -f "$tmp"' EXIT
              if ! bun2nix -o "$tmp"; then
                echo "bun2nix could not regenerate bun.nix from bun.lock; bun.nix may be out of sync." >&2
                exit 1
              fi
              if ! cmp -s "$tmp" bun.nix; then
                echo "bun.nix is out of sync with bun.lock; run 'stack update' or 'bun2nix -o bun.nix', add bun.nix to git and reload the devshell ('direnv reload') to use the updated cache." >&2
                exit 1
              fi
            '';
        };

        lockfile-exists = {
          description = "bun.nix lockfile exists for Nix builds";
          script = ''
            STACKPANEL_ROOT="''${STACKPANEL_ROOT:-$(pwd)}"
            test -f "$STACKPANEL_ROOT/bun.nix" || \
            find "$STACKPANEL_ROOT/apps" -name "bun.nix" -type f | head -1 | grep -q .
          '';
          severity = "warning";
          timeout = 5;
        };
      };
    })
  ];
}
