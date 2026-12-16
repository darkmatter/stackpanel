# Workspace setup for bundled Bun apps; no JS language pack required.
{
  pkgs,
  lib,
  bunPkg,
  workspaceDir,
  install,
  bunCacheDir ? null,
  bunInstallFlags ? null,
  missingBunNix ? false,
  missingBunNixPath ? "bun.nix",
}:
let
  dir =
    if lib.hasPrefix "/" workspaceDir then
      lib.escapeShellArg workspaceDir
    else
      ''"''${STACKPANEL_ROOT:-$PWD}"/${lib.escapeShellArg workspaceDir}'';
  installWorkspace = pkgs.writeShellScript "stackpanel-bun-install" ''
    set -eu
    cd -- "$1"
    ${import ./install-script.nix {
      inherit pkgs lib bunPkg;
      inherit bunInstallFlags;
      cacheMode = "shell";
      inherit bunCacheDir;
      force = false;
    }}
  '';
in
''
  # stackpanel-hook: bun-install
  # stackpanel-timeout: 120
  ${if bunCacheDir == null then "unset STACKPANEL_BUN_CACHE_DIR" else ''
    export STACKPANEL_BUN_CACHE_DIR=${lib.escapeShellArg bunCacheDir}
  ''}
  export PATH=${dir}/node_modules/.bin:"$PATH"
  ${lib.optionalString install.enable (if missingBunNix then ''
    printf 'Warning: bun.nix was not found at %s; skipping the cached Bun install.\n' ${lib.escapeShellArg missingBunNixPath} >&2
    echo "Run 'bun2nix -o bun.nix' and 'git add bun.nix' in the lock-owning workspace (use the configured filename if different), then 'direnv reload' or re-enter the devshell." >&2
  '' else ''
    ${installWorkspace} ${dir} || printf 'Bun install exited %s; continuing shell setup.\n' "$?" >&2
  '')}
''
