{ lib }:
{
  collectHooks =
    {
      hooks,
      pkgs,
      scriptsPackages ? { },
      isGlobalEval ? false,
    }:
    let
      validateHook =
        command: name: hook:
        let
          option = "stackpanel.hooks.${command}.${name}";
          inherit (hook) workingDir scriptRef;
        in
        if lib.count (source: source != null) [ hook.exec hook.path scriptRef hook.scriptPackage ] != 1 then
          throw "${option}: specify exactly one of exec, path, scriptRef, or scriptPackage"
        else if workingDir != null && (
          workingDir == "" || lib.hasPrefix "/" workingDir || builtins.elem ".." (lib.splitString "/" workingDir)
        ) then
          throw "${option}: workingDir must be a non-empty project-relative path without '..' segments"
        else if scriptRef != null && !(builtins.hasAttr scriptRef scriptsPackages) then
          throw "${option}: scriptRef '${scriptRef}' not found in stackpanel.scripts"
        else
          true;

      mkHookScript =
        command: name: hook:
        if hook.scriptPackage != null then
          hook.scriptPackage
        else if hook.scriptRef != null then
          scriptsPackages.${hook.scriptRef}
        else
          pkgs.writeShellApplication {
            name = lib.strings.sanitizeDerivationName "hook-${command}-${name}";
            inherit (hook) runtimeInputs;
            text = if hook.path != null then builtins.readFile hook.path else hook.exec;
          };

      descriptor =
        command: name: hook:
        assert validateHook command name hook;
        let
          drv = mkHookScript command name hook;
        in
        {
          id = "${command}:${name}";
          inherit command name;
          inherit (hook) module description phase priority timeout continueOnError workingDir;
          when = { inherit (hook.when) fileExists; };
          scriptPath = lib.getExe drv;
          scriptDrvPath = builtins.toString drv.drvPath;
        };

      sortKey = h: [
        h.command
        (if h.phase == "pre" then 0 else 1)
        h.priority
        (if h.module == null then "" else h.module)
        h.name
      ];
    in
    # Global evaluation passes a throwing pkgs thunk. Check the flag first.
    if isGlobalEval || pkgs == null then
      [ ]
    else
      lib.sort (a: b: sortKey a < sortKey b) (
        lib.concatMap (
          command: lib.mapAttrsToList (descriptor command) (lib.filterAttrs (_: hook: hook.enable) hooks.${command})
        ) (builtins.attrNames hooks)
      );
}
