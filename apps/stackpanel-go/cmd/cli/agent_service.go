package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/service"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/setupsession"
	"github.com/spf13/cobra"
)

var agentServiceCmd = &cobra.Command{
	Use:   "service",
	Short: "Manage the global user-level Stackpanel agent service",
	Long: `Install and manage the single per-user Stackpanel agent daemon.

The global service runs from your home directory via launchd (macOS) or
systemd --user (Linux) and serves every registered Stackpanel repository
from ~/.config/stackpanel/config.yaml.`,
}

var agentServiceInstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Install and start the global Stackpanel agent service",
	RunE:  runAgentServiceInstall,
}

var agentServiceUninstallCmd = &cobra.Command{
	Use:   "uninstall",
	Short: "Stop and remove the global Stackpanel agent service",
	RunE:  runAgentServiceUninstall,
}

var agentServiceStartCmd = &cobra.Command{
	Use:   "start",
	Short: "Start the installed global Stackpanel agent service",
	RunE:  runAgentServiceStart,
}

var agentServiceStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop the global Stackpanel agent service",
	RunE:  runAgentServiceStop,
}

var agentServiceRestartCmd = &cobra.Command{
	Use:   "restart",
	Short: "Restart the global Stackpanel agent service",
	RunE:  runAgentServiceRestart,
}

var agentServiceStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show status of the global Stackpanel agent service",
	RunE:  runAgentServiceStatus,
}

var agentServiceLogsCmd = &cobra.Command{
	Use:   "logs",
	Short: "Show logs from the global Stackpanel agent service",
	RunE:  runAgentServiceLogs,
}

func init() {
	agentServiceInstallCmd.Flags().Bool("force", false, "Overwrite an existing service definition")
	agentServiceInstallCmd.Flags().String("exec", "", "Path to the stack executable (defaults to stable PATH lookup)")
	agentServiceInstallCmd.Flags().Int("port", 9876, "Port for the global agent service")
	agentServiceInstallCmd.Flags().Bool("remote", false, "Enable remote access mode on the global agent service")

	agentServiceStatusCmd.Flags().Bool("json", false, "Output status as JSON")
	agentServiceStatusCmd.Flags().Int("port", 9876, "Port to health-check")

	agentServiceLogsCmd.Flags().BoolP("follow", "f", false, "Follow log output")
	agentServiceLogsCmd.Flags().IntP("lines", "n", 50, "Number of lines to display")

	agentServiceCmd.AddCommand(
		agentServiceInstallCmd,
		agentServiceUninstallCmd,
		agentServiceStartCmd,
		agentServiceStopCmd,
		agentServiceRestartCmd,
		agentServiceStatusCmd,
		agentServiceLogsCmd,
	)
	agentCmd.AddCommand(agentServiceCmd)
}

func runAgentServiceInstall(cmd *cobra.Command, _ []string) error {
	mgr, err := service.NewManager()
	if err != nil {
		return err
	}
	force, _ := cmd.Flags().GetBool("force")
	execPath, _ := cmd.Flags().GetString("exec")
	port, _ := cmd.Flags().GetInt("port")
	remote, _ := cmd.Flags().GetBool("remote")

	var execChosen string
	var gcProne bool
	if execPath != "" {
		resolved, err := service.ResolveExecutable(execPath)
		if err != nil {
			return err
		}
		execChosen, gcProne = resolved.Path, resolved.GCProne
	} else {
		self, _ := os.Executable()
		execChosen = preferredServiceExecutable(self)
		resolved, _ := service.ResolveExecutable(execChosen)
		gcProne = resolved.GCProne
	}

	// If an unmanaged Stackpanel agent is already occupying the port, stop it
	// cleanly so the newly installed service can take over.
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	if st, stErr := mgr.Status(); stErr != nil || !st.Running {
		if _, healthErr := setupsession.ReadHealth(&http.Client{Timeout: time.Second}, endpoint); healthErr == nil {
			if err := stopUnmanagedAgentOnPort(cmd.Context(), port, endpoint); err != nil {
				return fmt.Errorf("stop existing agent on %s: %w", endpoint, err)
			}
		}
	}

	if err := mgr.Install(service.InstallOptions{
		ExecPath: execChosen,
		Port:     port,
		Remote:   remote,
		Force:    force,
	}); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Installed global Stackpanel agent service (%s)\n", mgr.Backend())
	fmt.Fprintf(cmd.OutOrStdout(), "  Service:    %s\n", mgr.ServicePath())
	fmt.Fprintf(cmd.OutOrStdout(), "  Executable: %s\n", execChosen)
	if gcProne {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s is inside /nix/store and may be garbage-collected after upgrades. Reinstall with a stable PATH binary or --exec.\n", execChosen)
	}
	return nil
}

func runAgentServiceUninstall(cmd *cobra.Command, _ []string) error {
	mgr, err := service.NewManager()
	if err != nil {
		return err
	}
	if err := mgr.Uninstall(); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Uninstalled global Stackpanel agent service (%s)\n", mgr.Backend())
	return nil
}

func runAgentServiceStart(cmd *cobra.Command, _ []string) error {
	mgr, err := service.NewManager()
	if err != nil {
		return err
	}
	if err := mgr.Start(); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Started global Stackpanel agent service (%s)\n", mgr.Backend())
	return nil
}

func runAgentServiceStop(cmd *cobra.Command, _ []string) error {
	mgr, err := service.NewManager()
	if err != nil {
		return err
	}
	if err := mgr.Stop(); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Stopped global Stackpanel agent service (%s)\n", mgr.Backend())
	return nil
}

func runAgentServiceRestart(cmd *cobra.Command, _ []string) error {
	mgr, err := service.NewManager()
	if err != nil {
		return err
	}
	if err := mgr.Restart(); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Restarted global Stackpanel agent service (%s)\n", mgr.Backend())
	return nil
}

func runAgentServiceStatus(cmd *cobra.Command, _ []string) error {
	mgr, err := service.NewManager()
	if err != nil {
		return err
	}
	st, err := mgr.Status()
	if err != nil {
		return err
	}
	port, _ := cmd.Flags().GetInt("port")
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	health, healthErr := setupsession.ReadHealth(&http.Client{Timeout: 2 * time.Second}, endpoint)
	rtInfo, _ := service.ReadRuntimeInfo(port)

	jsonOut, _ := cmd.Flags().GetBool("json")
	if jsonOut {
		payload := map[string]any{
			"service":  st,
			"endpoint": endpoint,
			"healthy":  healthErr == nil,
		}
		if healthErr == nil {
			payload["health"] = health
		}
		if rtInfo != nil {
			payload["runtime"] = rtInfo
		}
		data, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return nil
	}

	fmt.Fprintf(cmd.OutOrStdout(), "Backend:   %s\n", st.Backend)
	fmt.Fprintf(cmd.OutOrStdout(), "Service:   %s\n", st.ServicePath)
	fmt.Fprintf(cmd.OutOrStdout(), "Installed: %v\n", st.Installed)
	fmt.Fprintf(cmd.OutOrStdout(), "Running:   %v\n", st.Running)
	if st.Detail != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "Detail:    %s\n", st.Detail)
	}
	if healthErr == nil {
		fmt.Fprintf(cmd.OutOrStdout(), "Health:    ok (%s, agent_id=%s)\n", endpoint, health.AgentID)
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "Health:    unreachable (%s)\n", endpoint)
	}
	return nil
}

func runAgentServiceLogs(cmd *cobra.Command, _ []string) error {
	mgr, err := service.NewManager()
	if err != nil {
		return err
	}
	follow, _ := cmd.Flags().GetBool("follow")
	lines, _ := cmd.Flags().GetInt("lines")
	return mgr.Logs(service.LogOptions{
		Follow: follow,
		Lines:  lines,
		Out:    cmd.OutOrStdout(),
	})
}
