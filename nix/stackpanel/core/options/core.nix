# ==============================================================================
# core.nix
#
# Core Stackpanel options - fundamental configuration for all projects.
#
# Defines the base options that control Stackpanel behavior:
#   - enable: Master switch for Stackpanel functionality
#   - root: Absolute project root path (optional override)
#   - root-marker: Filename for the root marker file (.stackpanel-root)
#   - dirs: Directory configuration (home, state, gen, config)
#   - direnv: Direnv integration settings
#   - gitignore: Reserved options for managed .gitignore generation
#
# The root marker system allows tools to find the project root from any
# subdirectory by walking up the tree looking for the marker file.
#
# Directory layout:
#   .stack/               (dirs.home)
#   ├── keys/             (dirs.keys - gitignored, persistent credentials)
#   ├── profile/          (dirs.profile - gitignored, ephemeral runtime/cache)
#   └── gen/              (dirs.gen - gitignored, generated files)
# ==============================================================================
{
  lib,
  config,
  ...
}:
{
  # Base stackpanel options
  options.stackpanel = {
    enable = lib.mkEnableOption "Enable Stackpanel" // {
      default = true;
    };
    debug = lib.mkEnableOption "Enable Stackpanel Debug Mode" // {
      default = false;
    };

    name = lib.mkOption {
      description = ''
        Name of your project. May be used for naming things and diplay purposes.
      '';
      type = lib.types.str;
      default = "my-project";
      example = "acme-storefront";
    };

    # Module requirements - what variables each enabled module needs
    # This is populated by modules and serialized to config JSON for agent/UI
    moduleRequirements = lib.mkOption {
      description = ''
        Variable requirements declared by enabled modules.
        Modules add entries here to declare what environment variables they need.
        The agent/UI can query this to show what's missing.

        Format: { moduleName = { requires = [ ... ]; provides = [ ... ]; }; }
      '';
      type = lib.types.attrsOf (
        lib.types.submodule {
          options = {
            requires = lib.mkOption {
              type = lib.types.listOf (
                lib.types.submodule {
                  options = {
                    key = lib.mkOption {
                      type = lib.types.str;
                      description = "Environment variable name required by the module.";
                      example = "DATABASE_URL";
                    };
                    description = lib.mkOption {
                      type = lib.types.str;
                      default = "";
                      description = "Human-readable help text explaining why the variable is needed.";
                      example = "PostgreSQL connection string used by the API server.";
                    };
                    sensitive = lib.mkOption {
                      type = lib.types.bool;
                      default = false;
                      description = "Whether the value should be hidden in UI output and handled as a secret.";
                    };
                    action = lib.mkOption {
                      type = lib.types.nullOr (
                        lib.types.submodule {
                          options = {
                            type = lib.mkOption {
                              type = lib.types.str;
                              description = "Action type shown by the UI when helping users resolve a missing variable.";
                              example = "add-secret";
                            };
                            label = lib.mkOption {
                              type = lib.types.str;
                              default = "";
                              description = "Button or link label displayed for the remediation action.";
                              example = "Add DATABASE_URL";
                            };
                            url = lib.mkOption {
                              type = lib.types.nullOr lib.types.str;
                              default = null;
                              description = "External URL where the user can create or retrieve the missing value.";
                              example = "https://console.neon.tech";
                            };
                          };
                        }
                      );
                      default = null;
                      description = "Action to resolve this variable if missing";
                    };
                  };
                }
              );
              default = [ ];
              description = "Environment variables required by this module before it can work correctly.";
            };
            provides = lib.mkOption {
              type = lib.types.listOf lib.types.str;
              default = [ ];
              description = "Environment variable names this module provides after setup or codegen completes.";
              example = [ "STACKPANEL_WEB_PORT" ];
            };
          };
        }
      );
      default = { };
    };

    project = lib.mkOption {
      description = ''
        Project metadata including type, owner, and repository information.
      '';
      type = lib.types.submodule {
        options = {
          name = lib.mkOption {
            description = "Project name used in generated metadata; defaults to stackpanel.name.";
            type = lib.types.str;
            default = config.stackpanel.name;
            example = "stackpanel";
          };
          type = lib.mkOption {
            description = "Project source type used for repository-aware integrations.";
            type = lib.types.str;
            default = "github";
            example = "github";
          };
          owner = lib.mkOption {
            description = "Owner/organization of the project repository";
            type = lib.types.str;
            default = "";
            example = "darkmatter";
          };
          repo = lib.mkOption {
            description = "Repository name without the owner or hosting provider prefix.";
            type = lib.types.str;
            default = "";
            example = "stackpanel";
          };
        };
      };
      default = { };
    };

    github = lib.mkOption {
      description = ''
        DEPRECATED: Use stackpanel.project.owner and stackpanel.project.repo instead.

        GitHub repository in 'owner/repo' format for this project. This value is
        used as a key for certain features like stable port calculation and
        user sync.
      '';
      type = lib.types.str;
      default =
        let
          inherit (config.stackpanel.project) owner;
          inherit (config.stackpanel.project) repo;
        in
        if owner != "" && repo != "" then "${owner}/${repo}" else "";
      example = "darkmatter/stackpanel";
    };
    # ----------------------------------------------------------------------------
    # Root Path
    # ----------------------------------------------------------------------------
    root = lib.mkOption {
      description = ''
        Absolute path to the project root. If set, this overrides PWD-based detection.

        The stackpanel flake module sets this automatically to `toString self`
        — the flake source as copied into the Nix store — which works for both
        pure and impure evaluation. Override it only if you need a different
        path (for example to point at the user's working tree to read
        gitignored build artifacts).
      '';
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = lib.literalExpression ''
        "/Users/alice/src/acme-storefront"
      '';
    };
    root-marker = lib.mkOption {
      description = ''
        Filename for the root marker file written to the project root.
        Contains the absolute path to the project root, allowing tools
        to find the project from any subdirectory. Add to .dockerignore
        and .gitignore so containers create their own marker.
      '';
      type = lib.types.str;
      default = ".stackpanel-root";
      example = ".stackpanel-root";
    };
    gitignore = lib.mkOption {
      description = ''
        Reserved options for managed `.gitignore` generation.

        Stackpanel core owns a block-managed section in `.gitignore` and merges
        entries from this option. This provides a stable, explicit API for common
        `.gitignore` presets while still allowing modules to contribute entries.

        The generated block is deduplicated and sorted.
      '';
      type = lib.types.submodule {
        options = {
          enable = lib.mkOption {
            type = lib.types.bool;
            default = true;
            description = "Whether Stackpanel should manage a `.gitignore` block.";
            example = true;
          };

          entries = lib.mkOption {
            type = lib.types.listOf lib.types.str;
            default = [ ];
            description = ''
              Additional `.gitignore` entries to include in the managed block.
            '';
            example = [
              "dist/"
              ".env.local"
              "result"
            ];
          };

          defaults = lib.mkOption {
            type = lib.types.submodule {
              options = {
                stackpanelState = lib.mkOption {
                  type = lib.types.bool;
                  default = true;
                  description = "Include the Stackpanel runtime state directory in the managed `.gitignore` block.";
                };

                localConfig = lib.mkOption {
                  type = lib.types.bool;
                  default = true;
                  description = "Include the machine-local Stackpanel config file in the managed `.gitignore` block.";
                };

                tasksDir = lib.mkOption {
                  type = lib.types.bool;
                  default = true;
                  description = "Include the generated `.tasks` directory in the managed `.gitignore` block.";
                };

                projectMarker = lib.mkOption {
                  type = lib.types.bool;
                  default = false;
                  description = "Include the root marker file (`stackpanel.root-marker`) in the managed `.gitignore` block.";
                };

                addProjectMarker = lib.mkOption {
                  type = lib.types.bool;
                  default = false;
                  description = ''
                    DEPRECATED: Use `stackpanel.gitignore.defaults.projectMarker` instead.
                    Backward-compatible alias for including `stackpanel.root-marker` in `.gitignore`.
                  '';
                };
              };
            };
            default = { };
            description = "Toggle built-in `.gitignore` presets managed by Stackpanel.";
            example = {
              stackpanelState = true;
              localConfig = true;
              tasksDir = true;
              projectMarker = false;
            };
          };
        };
      };
      default = { };
    };

    # ----------------------------------------------------------------------------
    # Directories
    # ----------------------------------------------------------------------------
    dirs = lib.mkOption {
      type = lib.types.submodule (
        { config, ... }:
        {
          options = {
            config = lib.mkOption {
              description = "Path to the primary Stackpanel config file used for evaluation.";
              type = lib.types.path;
              default = ../../../../.stack/config.nix;
              example = lib.literalExpression "./.stack/config.nix";
            };
            home = lib.mkOption {
              description = ''
                Root directory for stackpanel files (relative to project root).
                This is the ONLY configurable directory option.

                Subdirectories are automatically computed:
                  - keys/   (gitignored) - persistent credentials (AGE, AWS, step)
                  - profile/ (gitignored) - ephemeral runtime/cache (safe to rm)
                  - gen/   (gitignored) - generated IDE configs, schemas
                  - data/ (checked in) -  nix-backed configuration db

                Example: ".stack" → keys at ".stack/keys", profile at ".stack/profile"
              '';
              type = lib.types.str;
              default = ".stack";
              example = ".config/stackpanel";
            };
            # ================================================================
            # COMPUTED PATHS (read-only, derived from home)
            # These cannot be configured - change `home` instead.
            # ================================================================
            keys = lib.mkOption {
              description = ''
                Full keys directory path (relative to project root).
                Persistent credentials only. Computed as: dirs.home + "/keys"
              '';
              type = lib.types.str;
              default = "${config.home}/keys";
              readOnly = true;
              example = ".stack/keys";
            };
            profile = lib.mkOption {
              description = ''
                Full profile directory path (relative to project root).
                Ephemeral runtime/cache (safe to delete). Computed as: dirs.home + "/profile"
                Replaces legacy state/ for stackpanel.json, shell.log, etc.
              '';
              type = lib.types.str;
              default = "${config.home}/profile";
              readOnly = true;
              example = ".stack/profile";
            };
            state = lib.mkOption {
              description = ''
                DEPRECATED: Use dirs.profile. Alias for profile for backward compatibility.
              '';
              type = lib.types.str;
              default = "${config.home}/profile";
              readOnly = true;
              example = ".stack/profile";
            };
            data = lib.mkOption {
              description = ''
                Full data directory path (relative to project root).
                Computed as: dirs.home + "/data"
                This is read-only - configure dirs.home instead.
              '';
              type = lib.types.str;
              default = "${config.home}/data";
              readOnly = true;
              example = ".stack/data";
            };
            gen = lib.mkOption {
              description = ''
                Full generated files directory path (relative to project root).
                Computed as: dirs.home + "/gen"
                This is read-only - configure dirs.home instead.
              '';
              type = lib.types.str;
              default = "${config.home}/gen";
              readOnly = true;
              example = ".stack/gen";
            };
          };
        }
      );
      default = { };
      description = "Directory layout used by Stackpanel for config, keys, runtime profile, data, and generated files.";
      example = {
        home = ".stack";
      };
    };

    # Direnv configuration
    direnv = {
      hide-env-diff = lib.mkOption {
        description = "Hide direnv's environment diff log line when the user's direnv.toml supports it.";
        type = lib.types.bool;
        default = true;
        example = false;
      };
      update-check = lib.mkOption {
        description = "Check for available flake input and Stackpanel updates on direnv entry and print a notice when updates exist.";
        type = lib.types.bool;
        default = true;
        example = false;
      };
    };

    git-hooks = lib.mkOption {
      type = lib.types.attrsOf lib.types.anything;
      default = { };
      description = "Git hooks configuration fragment (consumed by git-hooks.nix).";
      example = lib.literalExpression ''
        {
          pre-commit = {
            enable = true;
            stages = [ "pre-commit" ];
          };
        }
      '';
    };

    checks = lib.mkOption {
      type = lib.types.attrsOf lib.types.package;
      default = { };
      description = "Additional flake check derivations contributed by Stackpanel modules.";
      example = lib.literalExpression ''
        {
          formatting = pkgs.runCommand "format-check" {} "touch $out";
        }
      '';
    };

    lazyNamespaces = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = ''
        Stackpanel options that the JSON serializer must not traverse or force.
        A bare name skips only that top-level option. Use `**.<key>` to skip an
        attribute with that name at any depth, including the root and records
        in lists. Publish displayable metadata separately under serializable.<id>.
      '';
      example = [ "myBuilds" "**.builderArgs" ];
    };

    moduleOutputs = lib.mkOption {
      type = lib.types.attrsOf lib.types.unspecified;
      readOnly = true;
      default =
        ((import ../../lib/serialize.nix { inherit lib; }).outputDescriptors config.stackpanel)
        .moduleOutputs;
      description = "Public files, scripts, packages, tasks, services and doctor checks indexed by declaring module ID.";
    };

    # Serializable configuration for the agent/CLI
    # Modules can add their config here for JSON serialization
    serializable = lib.mkOption {
      type = lib.types.attrsOf lib.types.anything;
      default = { };
      description = ''
        Serializable configuration data for the agent and CLI.
        Each key identifies a module and contains only data intended for public
        display (no credentials, package closures, or environment values).
        The CLI and flake publish this map under `serializable` and expose its
        namespaces at the top level unless occupied by a core state field.
      '';
      example = {
        myModule = {
          featureX = true;
          count = 42;
        };
      };
    };

    util = lib.mkOption {
      type = lib.types.anything;
      internal = true;
      visible = false; # Hide from documentation to avoid serialization issues
      description = "Internal Stackpanel utility functions injected for modules; hidden from generated user docs.";
      default = {
        log = {
          debug = _: "";
          info = _: "";
          error = _: "";
          log = _: "";
        };
      };
    };

    experimental = lib.mkOption {
      type = lib.types.submodule (
        _: {
          options = {
            enable = lib.mkOption {
              type = lib.types.bool;
              default = false;
              description = "Enable experimental features.";
            };

            enableCaddy = lib.mkOption {
              type = lib.types.bool;
              default = false;
              description = "Enable Caddy server.";
            };
          };
        }
      );
      default = { };
      description = "Experimental features and configuration options.";
      example = {
        enable = true;
      };
    };
  };

}
