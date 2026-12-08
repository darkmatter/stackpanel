// ports.go exposes the deterministic port computation as a standalone command.
//
// Useful for shell scripts, CI, and external tooling that need to discover
// a service's port without entering the Nix devshell. The algorithm is
// intentionally simple (MD5-based) so it can be reimplemented in any language.
package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	nixeval "github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixeval"
	svc "github.com/darkmatter/stackpanel/stackpanel-go/pkg/services"
	"github.com/spf13/cobra"
)

// portsConfig is a minimal struct for the fields we need from the evaluated config.
// We only need the project identifier — the port computation is done locally
// via svc.BasePort / svc.StablePort, not by Nix.
type portsConfig struct {
	Github      string `json:"github"`
	ProjectName string `json:"projectName"`
	Name        string `json:"name"`
}

var evalPortsConfig = func(ctx context.Context) (portsConfig, error) {
	b, err := nixeval.EvalOnce(ctx, nixeval.EvalOnceParams{
		Expression: nixeval.StackpanelConfigPreset,
	})
	if err != nil {
		return portsConfig{}, fmt.Errorf("failed to evaluate config: %w", err)
	}
	var config portsConfig
	if err := json.Unmarshal(b, &config); err != nil {
		return portsConfig{}, fmt.Errorf("failed to unmarshal config: %w", err)
	}
	return config, nil
}

func projectRepoFromConfig(cfg portsConfig) (string, error) {
	if cfg.Github != "" {
		return cfg.Github, nil
	}
	if cfg.ProjectName != "" {
		return cfg.ProjectName, nil
	}
	if cfg.Name != "" {
		return cfg.Name, nil
	}
	return "", fmt.Errorf("could not determine project repo or name from config")
}

// resolvePortTarget parses positional arguments and --repo/--service flags into
// a (repo, service) pair.
//
// Supported forms:
//   - stack port                         -> ("", "")             current project base port
//   - stack port postgres                -> ("", "postgres")     current project service port
//   - stack port foo/bar                 -> ("foo/bar", "")      explicit repo base port
//   - stack port foo/bar/postgres        -> ("foo/bar", "postgres")
//   - stack port foo/bar postgres        -> ("foo/bar", "postgres")
//   - stack port foo/bar --service web   -> ("foo/bar", "web")
//   - stack port --repo foo/bar          -> ("foo/bar", "")
//   - stack port --repo foo/bar postgres -> ("foo/bar", "postgres")
func resolvePortTarget(args []string, repoFlag, serviceFlag string) (string, string, error) {
	switch len(args) {
	case 0:
		return repoFlag, serviceFlag, nil
	case 1:
		arg := args[0]
		if arg == "" {
			return "", "", fmt.Errorf("argument cannot be empty")
		}
		if strings.Contains(arg, "/") {
			parts := strings.Split(arg, "/")
			if len(parts) != 2 && len(parts) != 3 {
				return "", "", fmt.Errorf(
					"invalid target %q: expected owner/repo or owner/repo/service",
					arg,
				)
			}
			for _, p := range parts {
				if p == "" {
					return "", "", fmt.Errorf(
						"invalid target %q: expected owner/repo or owner/repo/service",
						arg,
					)
				}
			}
			if repoFlag != "" {
				return "", "", fmt.Errorf("repo specified both as positional argument and --repo flag")
			}
			posRepo := parts[0] + "/" + parts[1]
			posService := ""
			if len(parts) == 3 {
				posService = parts[2]
			}
			if posService != "" && serviceFlag != "" {
				return "", "", fmt.Errorf(
					"service specified both as positional argument and --service flag",
				)
			}
			if posService == "" {
				posService = serviceFlag
			}
			return posRepo, posService, nil
		}
		if serviceFlag != "" {
			if repoFlag != "" {
				return "", "", fmt.Errorf("repo specified both as positional argument and --repo flag")
			}
			return arg, serviceFlag, nil
		}
		return repoFlag, arg, nil
	case 2:
		posRepo, posService := args[0], args[1]
		if posRepo == "" || posService == "" {
			return "", "", fmt.Errorf("repo and service arguments cannot be empty")
		}
		if repoFlag != "" {
			return "", "", fmt.Errorf("repo specified both as positional argument and --repo flag")
		}
		if serviceFlag != "" {
			return "", "", fmt.Errorf(
				"service specified both as positional argument and --service flag",
			)
		}
		return posRepo, posService, nil
	default:
		return "", "", fmt.Errorf("accepts at most 2 arg(s), received %d", len(args))
	}
}

var ports = newPortCmd()

func newPortCmd() *cobra.Command {
	return newPortCmdWithEval(evalPortsConfig)
}

func newPortCmdWithEval(
	evalFn func(context.Context) (portsConfig, error),
) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "port [owner/repo[/service] | service] [service]",
		Short: "Deterministic stable port assignment for services",
		Long: `Compute a port using the Stackpanel conventional port assignment algorithm.

Stackpanel uses a simple deterministic algorithm to assign stable ports to development services.
The convention affords a couple of conveniences:
	- Simple to compute from any language
	- Ports can be known ahead of time
	- Avoids port conflicts between projects
	- Removes the need to pass ports around in config files or environment variables

The algorithm to compute a port is as follows:
  1. Define a range computation as follow:

			// $\text{range} = \text{int}(\mathrm{md5}(\text{"owner/repo"})) \bmod 7000$
			// $\text{min} = f - (f \bmod 100)$
			// $\text{project\_port\_min} = \text{min} + 3000$


	2. This gives us a base port like 5500 or 3200 - the base port is always rounded down to the nearest 100, and the last two digits are owned by this project, giving us 100 ports to assign to services.

	3. Perform the same computation over the project's range to get the service port:

		service_offset = int(md5("owner/repo/service_name")) % 100
		service_port = floor(project_port_min + service_offset)

  The numeric value of the hash is determined by taking the first 4 hex characters of the md5 hash and converting them to an integer (base16).

To keep it simple, there is no conflict resolution mechanism - if you run into this just change the
service name or add a prefix to it.

`,
		Example: `  # Base port for the current project
  stack port

  # Service port for the current project
  stack port postgres

  # Base port for a specific repo (does not require being inside a project)
  stack port foo/bar

  # Service port for a specific repo
  stack port foo/bar/postgres
  stack port foo/bar postgres
  stack port foo/bar --service postgres`,
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			serviceFlag, _ := cmd.Flags().GetString("service")
			repoFlag, _ := cmd.Flags().GetString("repo")

			repo, service, err := resolvePortTarget(args, repoFlag, serviceFlag)
			if err != nil {
				return err
			}

			if repo == "" {
				ctx := cmd.Context()
				if ctx == nil {
					ctx = context.Background()
				}
				config, err := evalFn(ctx)
				if err != nil {
					return err
				}
				repo, err = projectRepoFromConfig(config)
				if err != nil {
					return err
				}
			}

			var port int
			if service != "" {
				port = svc.StablePort(repo, service)
			} else {
				port = svc.BasePort(repo)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d\n", port)
			return err
		},
	}

	cmd.Flags().
		String("repo", "", "git repo formatted as `owner/repo` to use for port computation")
	cmd.Flags().String("service", "", "service name to use for port computation")
	return cmd
}

func init() {
	rootCmd.AddCommand(ports)
}
