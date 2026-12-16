# Workspace setup for bundled Bun apps; no JS language pack required.
{
  pkgs,
  lib,
  bunPkg,
  workspaceDir,
  install,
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
      inherit pkgs lib bunPkg install;
      force = false;
    }}
  '';
in
''
  _stackpanel_bun_dir=${dir}
  export PATH="$_stackpanel_bun_dir/node_modules/.bin:$PATH"
  ${lib.optionalString install.enable ''${installWorkspace} "$_stackpanel_bun_dir" || return $?''}
  unset _stackpanel_bun_dir
''
