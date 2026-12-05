# ==============================================================================
# match.nix - Shared deterministic repo-profile matcher option type
#
# Declared on modules (`stackpanel.modules.<id>.match`) and adoption offers
# (`stackpanel.addons.<id>.match`). Evaluated deterministically by the CLI
# against the repository profile detected during `stack setup`.
# ==============================================================================
{ lib }:
let
  matchType = lib.types.submodule {
    options = {
      languages = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        description = "Languages that make this relevant (OR'd, canonical aliases supported).";
        example = [
          "ts"
          "py"
        ];
      };

      frameworks = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        description = "Frameworks that make this relevant (OR'd).";
        example = [
          "nextjs"
          "astro"
        ];
      };

      tools = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        description = "Tools or test runners that make this relevant (OR'd).";
        example = [
          "oxlint"
          "playwright"
        ];
      };

      services = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        description = "Services that make this relevant (OR'd).";
        example = [
          "postgres"
          "redis"
        ];
      };

      deployment = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        description = "Deployment targets that make this relevant (OR'd).";
        example = [
          "fly"
          "terraform"
        ];
      };
    };
  };
in
{
  inherit matchType;

  mkMatchOption =
    description:
    lib.mkOption {
      type = lib.types.nullOr matchType;
      default = null;
      inherit description;
      example = {
        languages = [
          "ts"
          "py"
        ];
        tools = [ "playwright" ];
      };
    };
}
