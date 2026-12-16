{ lib, config, ... }@args:
let
  inherit (lib) mkOption types;
  hookType = types.submodule {
    options = {
      enable = mkOption {
        type = types.bool;
        default = true;
        description = "Whether to run this hook.";
      };
      module = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "ID of the Stackpanel module that owns this hook, if any.";
      };
      phase = mkOption {
        type = types.enum [ "pre" "post" ];
        default = "post";
        description = "Run before (pre) or after (post) the command.";
      };
      priority = mkOption {
        type = types.int;
        default = 100;
        description = "Run lower priorities first within the command phase.";
      };
      description = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "Human-readable summary of the hook.";
      };
      exec = mkOption {
        type = types.nullOr types.lines;
        default = null;
        description = "Inline shell body. Set exactly one of exec, path, scriptRef, or scriptPackage.";
      };
      path = mkOption {
        type = types.nullOr types.path;
        default = null;
        description = "Shell source file to package instead of an inline exec body.";
      };
      scriptRef = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "Name of a stackpanel.scripts entry to use as the executable.";
      };
      scriptPackage = mkOption {
        type = types.nullOr types.package;
        default = null;
        description = "Package whose main executable implements the hook.";
      };
      runtimeInputs = mkOption {
        type = types.listOf types.package;
        default = [ ];
        description = "Packages added to PATH for exec and path hooks.";
      };
      workingDir = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "Project-relative working directory without '..' segments; null uses the project root.";
      };
      timeout = mkOption {
        type = types.ints.unsigned;
        default = 300;
        description = "Maximum runtime in seconds; zero disables the timeout.";
      };
      continueOnError = mkOption {
        type = types.bool;
        default = false;
        description = "Continue the command and remaining hooks if this hook fails.";
      };
      when.fileExists = mkOption {
        type = types.listOf types.str;
        default = [ ];
        description = "Run only when all listed files exist relative to the hook's working directory.";
      };
    };
  };
  inherit (import ../../lib/hooks.nix { inherit lib; }) collectHooks;
in
{
  options.stackpanel = {
    hooks = lib.genAttrs [ "update" "setup" "codegen" "deploy" ] (command: mkOption {
      type = types.attrsOf hookType;
      default = { };
      description = "Named hooks for stack ${command}.";
    });
    hooksList = mkOption {
      type = types.listOf types.unspecified;
      readOnly = true;
      default = collectHooks {
        inherit (config.stackpanel) hooks;
        scriptsPackages = config.stackpanel.scriptsConfig.packages or { };
        pkgs = args.pkgs or (config._module.args.pkgs or null);
        isGlobalEval = args.isGlobalEval or false;
      };
      description = "Enabled CLI hooks in command, phase, priority, module, and name order.";
    };
  };
}
