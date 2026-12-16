# ==============================================================================
# default.nix - Bun Module Entry Point
#
# Bun/TypeScript application support using bun2nix for hermetic packaging.
#
# Components:
# - meta.nix: Static metadata for discovery
# - module.nix: Options, packages, scripts, health checks
# - ui.nix: UI panel definitions
#
# Usage:
#   stackpanel.apps.my-app = {
#     path = "apps/web";
#     bun.enable = true;
#   };
#
# appBuildProviders.bun.my-app supplies the package for `nix build .#my-app`.
# Pin the runtime with stackpanel.bun.package. Set bunDeps to a bun2nix cache
# or fetchBunDeps to its fetch arguments to use that cache on shell entry.
# bunInstallFlags replaces all install arguments: include --frozen-lockfile,
# --offline and --ignore-scripts to retain those cached shell defaults. Apps
# can override all three options. Disable shell installs with install.enable = false;
# an active JavaScript pack installer takes precedence.
# ==============================================================================
{
  ...
}:
{
  imports = [
    ./module.nix
    ./catalog.nix
    ./ui.nix
  ];
}
