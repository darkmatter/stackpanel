// connect_handlers.go contains Connect-RPC handlers for installed devshell
// packages, process-compose process listing, and the full evaluated Nix config.
// These read from the FlakeWatcher cache or the process-compose HTTP API.

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"connectrpc.com/connect"
	gopb "github.com/darkmatter/stackpanel/packages/proto/gen/gopb"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixeval"
)

// =============================================================================
// Nixpkgs Package Management Handlers
// =============================================================================

// GetInstalledPackages returns packages from the FlakeWatcher cache, which tracks
// the evaluated devshell packages and invalidates on flake.nix changes.
// Falls back to an empty list rather than erroring — the UI handles this gracefully.
func (s *AgentServiceServer) GetInstalledPackages(
	ctx context.Context,
	req *connect.Request[gopb.GetInstalledPackagesRequest],
) (*connect.Response[gopb.InstalledPackagesResponse], error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	rt, err := s.server.requestRuntime(req.Header())
	if err != nil {
		return nil, err
	}
	scoped := s.server.forRuntime(rt)

	var packages []*gopb.InstalledPackage

	// Try FlakeWatcher first (preferred - has file watching and smart caching)
	if scoped.flakeWatcher != nil {
		flakePackages, err := scoped.flakeWatcher.GetPackages(ctx)
		if err == nil {
			for _, pkg := range flakePackages {
				packages = append(packages, &gopb.InstalledPackage{
					Name:     pkg.Name,
					Version:  pkg.Version,
					AttrPath: pkg.AttrPath,
					Source:   pkg.Source,
				})
			}
			return connect.NewResponse(&gopb.InstalledPackagesResponse{
				Packages: packages,
				Count:    int32(len(packages)),
			}), nil
		}
	}

	// Return empty list on error
	return connect.NewResponse(&gopb.InstalledPackagesResponse{
		Packages: packages,
		Count:    0,
	}), nil
}

// =============================================================================
// Process-Compose Handlers
// =============================================================================

// GetProcesses returns all process-compose processes across every namespace
// for the process management UI panel.
func (s *AgentServiceServer) GetProcesses(
	ctx context.Context,
	req *connect.Request[gopb.GetProcessesRequest],
) (*connect.Response[gopb.GetProcessesResponse], error) {
	rt, err := s.server.requestRuntime(req.Header())
	if err != nil {
		return nil, err
	}
	scoped := s.server.forRuntime(rt)

	resp := &gopb.GetProcessesResponse{
		Available: false,
		Running:   false,
		Processes: []*gopb.ProcessInfo{},
	}

	// Use HTTP API instead of CLI for better performance
	client := getProcessComposeClient()
	apiURL := scoped.getProcessComposeBaseURL(ctx) + "/processes"

	httpResp, err := client.Get(apiURL)
	if err != nil {
		resp.Error = "process-compose server not running"
		return connect.NewResponse(resp), nil
	}
	defer httpResp.Body.Close()

	body, err := io.ReadAll(httpResp.Body)
	if err != nil {
		resp.Error = "failed to read response"
		return connect.NewResponse(resp), nil
	}

	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		resp.Error = fmt.Sprintf("process-compose returned status %d", httpResp.StatusCode)
		return connect.NewResponse(resp), nil
	}

	// Parse the JSON output from the HTTP API
	var pcOutput struct {
		Data []struct {
			Name       string  `json:"name"`
			Namespace  string  `json:"namespace"`
			Status     string  `json:"status"`
			PID        int     `json:"pid"`
			ExitCode   int     `json:"exit_code"`
			Restarts   int     `json:"restarts"`
			SystemTime string  `json:"system_time"`
			IsRunning  bool    `json:"is_running"`
			IsReady    string  `json:"is_ready"`
			Mem        int64   `json:"mem"`
			CPU        float64 `json:"cpu"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &pcOutput); err != nil {
		resp.Error = "failed to parse process-compose output"
		return connect.NewResponse(resp), nil
	}

	resp.Available = true

	for _, p := range pcOutput.Data {
		resp.Processes = append(resp.Processes, &gopb.ProcessInfo{
			Name:       p.Name,
			Namespace:  p.Namespace,
			Status:     p.Status,
			Pid:        int32(p.PID),
			ExitCode:   int32(p.ExitCode),
			IsRunning:  p.IsRunning,
			Restarts:   int32(p.Restarts),
			SystemTime: p.SystemTime,
		})
	}

	resp.Running = len(resp.Processes) > 0

	return connect.NewResponse(resp), nil
}

// =============================================================================
// Full Nix Config Handlers
// =============================================================================

// GetNixConfig returns the full evaluated Nix configuration as JSON.
// Prefers the FlakeWatcher cache (invalidated by fsnotify on .nix file changes)
// and falls back to a fresh `nix eval` if unavailable. The "source" field in the
// response lets the UI indicate whether data is cached or freshly evaluated.
func (s *AgentServiceServer) GetNixConfig(
	ctx context.Context,
	req *connect.Request[gopb.GetNixConfigRequest],
) (*connect.Response[gopb.NixConfigResponse], error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	rt, err := s.server.requestRuntime(req.Header())
	if err != nil {
		return nil, err
	}
	if req.Msg.Refresh && rt.flake != nil {
		rt.flake.InvalidateAll()
	}
	config, updated, cached, err := authenticatedProjectConfig(ctx, rt)
	if err != nil {
		return nil, err
	}
	configJSON, err := json.Marshal(configWithUIReviews(rt.root, moduleStoreRoot, config, s.server.config.Port))
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	source := "fresh_eval"
	if rt.flake != nil {
		source = "flake_watcher"
	}

	return connect.NewResponse(&gopb.NixConfigResponse{
		ConfigJson:  string(configJSON),
		LastUpdated: updated.Format(time.RFC3339),
		Cached:      cached,
		Source:      source,
	}), nil
}

// Authenticated editors need the full project config (including variable
// values); module metadata and frames must use loadModuleState instead.
func authenticatedProjectConfig(
	ctx context.Context,
	rt *projectRuntime,
) (map[string]any, time.Time, bool, error) {
	if rt == nil || rt.root == "" {
		return nil, time.Time{}, false, invalidModuleState("no project selected")
	}
	if rt.flake != nil {
		data, err := rt.flake.GetConfig(ctx)
		updated, cached := rt.flake.ConfigStatus()
		if err != nil {
			return nil, time.Time{}, false, projectConfigEvalError(ctx, err)
		}
		return data, updated, cached, nil
	}
	raw, err := nixeval.EvalOnce(ctx, nixeval.EvalOnceParams{
		ProjectRoot: rt.root,
		Expression:  nixeval.ProjectAttr("stackpanelConfig"),
		Timeout:     30 * time.Second,
	})
	if err != nil {
		return nil, time.Time{}, false, projectConfigEvalError(ctx, err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return nil, time.Time{}, false, invalidModuleState(
			"invalid evaluated project config",
		)
	}
	return data, time.Now(), false, nil
}

func projectConfigEvalError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return moduleEvalError(ctx, err)
	}
	return invalidModuleState(
		"could not evaluate the selected project's stackpanelConfig",
	)
}
