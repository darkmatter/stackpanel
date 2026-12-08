// connect_service.go implements the core Connect-RPC AgentService handlers for
// project info and command execution.

package server

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"
	gopb "github.com/darkmatter/stackpanel/packages/proto/gen/gopb"
)

// AgentServiceServer implements the Connect-RPC AgentService interface.
// It delegates to the underlying *Server for all state and I/O, acting as a
// thin proto-to-Go translation layer. The REST handlers in api_handlers.go
// provide equivalent functionality for simpler endpoints.
type AgentServiceServer struct {
	server *Server
}

// NewAgentServiceServer creates a new AgentServiceServer.
func NewAgentServiceServer(s *Server) *AgentServiceServer {
	return &AgentServiceServer{server: s}
}

// =============================================================================
// Project
// =============================================================================

// GetProject returns the request's resolved project (from X-Stackpanel-Project,
// falling back to current/default) and its well-known directory paths.
// The .stack/ subdirectories follow a fixed layout: data/, gen/, state/, secrets/.
func (s *AgentServiceServer) GetProject(
	ctx context.Context,
	req *connect.Request[gopb.GetProjectRequest],
) (*connect.Response[gopb.GetProjectResponse], error) {
	projectID := strings.TrimSpace(req.Header().Get(projectHeader))
	root, err := s.server.resolveProjectRoot(projectID)
	if err != nil {
		if projectID == "" && connect.CodeOf(err) == connect.CodeFailedPrecondition {
			return nil, connect.NewError(
				connect.CodeNotFound,
				fmt.Errorf("no project selected"),
			)
		}
		return nil, err
	}

	name := filepath.Base(root)
	if s.server.projectMgr != nil {
		if ucm := s.server.projectMgr.UserConfigManager(); ucm != nil {
			if p := ucm.GetProject(root); p != nil && p.Name != "" {
				name = p.Name
			}
		}
	}

	homeDir := filepath.Join(root, ".stack")
	return connect.NewResponse(&gopb.GetProjectResponse{
		Project: &gopb.Project{
			Path:   root,
			Name:   name,
			Github: "", // TODO: Read from nix config
			Dirs: &gopb.Directories{
				Home:    homeDir,
				Data:    filepath.Join(homeDir, "data"),
				Gen:     filepath.Join(homeDir, "gen"),
				State:   filepath.Join(homeDir, "state"),
				Secrets: filepath.Join(homeDir, "secrets"),
			},
		},
	}), nil
}

// =============================================================================
// Command Execution
// =============================================================================

func (s *AgentServiceServer) Exec(
	ctx context.Context,
	req *connect.Request[gopb.ExecRequest],
) (*connect.Response[gopb.ExecResponse], error) {
	rt, err := s.server.requestRuntime(req.Header())
	if err != nil {
		return nil, err
	}

	cwd := rt.root
	if req.Msg.Cwd != "" {
		cwd = req.Msg.Cwd
	}

	// Proto uses map[string]string; the executor expects KEY=value slices
	var env []string
	for k, v := range req.Msg.Env {
		env = append(env, fmt.Sprintf("%s=%s", k, v))
	}

	res, err := rt.exec.RunWithOptions(req.Msg.Command, cwd, env, req.Msg.Args...)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&gopb.ExecResponse{
		ExitCode: int32(res.ExitCode),
		Stdout:   res.Stdout,
		Stderr:   res.Stderr,
	}), nil
}
