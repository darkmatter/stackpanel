# ==============================================================================
# binary-cache.nix
#
# Binary cache integration for development shells.
#
# Options + implementation colocated in a single self-contained module.
# ==============================================================================
{
  pkgs,
  lib,
  config,
  ...
}:
let
  cfg = config.stackpanel.binary-cache;
  cachixCfg = cfg.cachix;
  gradient = cfg.gradient;
  tokenPathValue = if cachixCfg.token-path == null then "" else toString cachixCfg.token-path;
in
{
  # ── Options ──────────────────────────────────────────────────────────────────
  options.stackpanel.binary-cache = {
    enable = lib.mkEnableOption ''
      binary cache integration for faster Nix builds in devshell and CI.
    '';

    gradient = {
      enable = lib.mkEnableOption "Gradient binary cache integration";

      server = lib.mkOption {
        type = lib.types.str;
        default = "";
        apply = server: builtins.head (builtins.split "/+$" server);
        example = "https://gradient.darkmatter.io";
        description = "Gradient server base URL.";
      };

      cache = lib.mkOption {
        type = lib.types.str;
        default = "";
        example = "main";
        description = "Gradient cache name (the path segment in `<server>/cache/<cache>`).";
      };

      cacheUrl = lib.mkOption {
        type = lib.types.str;
        readOnly = true;
        default =
          if gradient.server != "" && gradient.cache != "" then
            "${gradient.server}/cache/${gradient.cache}"
          else
            "";
        description = "Derived Gradient binary cache substituter URL.";
      };

      public-key = lib.mkOption {
        type = lib.types.str;
        default = "";
        example = "gradient.darkmatter.io-main:...";
        description = "Trusted public key for verifying Gradient cache signatures.";
      };

      netrc-file = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "/etc/nix/netrc";
        description = ''
          Optional path to a netrc file for private Gradient caches
          (`machine <host> login gradient password <api-key>`).
          Passed to Nix via `netrc-file` in `NIX_CONFIG`; leave `null` for public caches.
        '';
      };
    };

    cachix = {
      enable = lib.mkEnableOption ''
        Cachix integration that installs cachix and exports cache env vars.
      '';

      cache = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = ''
          Cachix cache name used by local scripts and CI when pushing build
          outputs. This is the short cache name, not the full substituter URL.
        '';
        example = "darkmatter";
      };

      token-path = lib.mkOption {
        type = lib.types.nullOr lib.types.path;
        default = null;
        description = ''
          Path to a local file containing a Cachix auth token. When present, the
          devshell exports its contents as CACHIX_AUTH_TOKEN.

          Prefer an encrypted or machine-local path; do not commit plaintext
          token files.
        '';
        example = lib.literalExpression ''config.stackpanel.dirs.state + "/cachix-token"'';
      };
    };
  };

  # ── Config ───────────────────────────────────────────────────────────────────
  config = lib.mkIf cfg.enable {
    stackpanel.devshell.packages = lib.mkIf cachixCfg.enable [ pkgs.cachix ];

    stackpanel.devshell.hooks.before = lib.mkAfter (
      [
        ''
          if [[ "${lib.boolToString cachixCfg.enable}" == "true" ]]; then
            if [[ -n "${cachixCfg.cache}" ]]; then
              export CACHIX_CACHE_NAME="${cachixCfg.cache}"
            fi

            if [[ -n "${tokenPathValue}" ]]; then
              if [[ -f "${tokenPathValue}" ]]; then
                export CACHIX_AUTH_TOKEN="$(cat "${tokenPathValue}")"
              fi
            fi
          fi
        ''
      ]
      ++ lib.optional gradient.enable (
        let
          nixSettings =
            lib.optional (gradient.cacheUrl != "") "extra-substituters = ${gradient.cacheUrl}"
            ++ lib.optional (gradient.public-key != "") "extra-trusted-public-keys = ${gradient.public-key}"
            ++ lib.optional (gradient.netrc-file != null) "netrc-file = ${gradient.netrc-file}";
        in
        lib.concatStringsSep "\n" (
          lib.mapAttrsToList (name: value: "export ${name}=${lib.escapeShellArg value}") (
            lib.filterAttrs (_: value: value != "") {
              GRADIENT_SERVER = gradient.server;
              GRADIENT_CACHE = gradient.cache;
              GRADIENT_CACHE_URL = gradient.cacheUrl;
              GRADIENT_PUBLIC_KEY = gradient.public-key;
            }
          )
        )
        + lib.optionalString (nixSettings != [ ]) ''

          case ''${NIX_CONFIG-} in
            ""|*$'\n') ;;
            *) NIX_CONFIG+=$'\n' ;;
          esac
          export NIX_CONFIG+=${lib.escapeShellArg (lib.concatStringsSep "\n" nixSettings)}
        ''
      )
    );
  };
}
