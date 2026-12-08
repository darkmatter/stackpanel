// Package server implements the localhost HTTP agent that bridges the web UI
// to the local Nix development environment. It provides REST + Connect-RPC APIs,
// SSE for real-time config change notifications, JWT auth via a browser popup
// pairing flow, and file watching for automatic Nix re-evaluation.
//
// The web UI (React/TanStack Start) connects here over HTTP. Auth works via a
// pairing popup: user opens /pair in their browser, approves, and the UI stores
// the returned JWT in localStorage.
package server

import (
	"fmt"
	"html/template"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/darkmatter/stackpanel/packages/proto/gen/gopb/gopbconnect"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/config"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/project"
	sharedexec "github.com/darkmatter/stackpanel/stackpanel-go/pkg/exec"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixdata"
	"github.com/rs/zerolog/log"
)

// Server is the main agent server that runs on localhost (default :9876).
// It manages a single active project at a time but supports switching between
// multiple registered projects. Most endpoints require JWT auth and an open project.
type Server struct {
	config     *config.Config
	httpServer *http.Server
	exec       *sharedexec.Executor

	// store provides transport-agnostic Nix data read/write/patch operations.
	// Shared with the CLI via pkg/nixdata so both can read/modify .stack/data/*.nix files.
	store *nixdata.Store

	projectMgr *project.Manager

	jwtManager   *JWTManager
	pairTemplate *template.Template // HTML page served at /pair for the browser popup auth flow
	pairReturns  pairReturnStore

	// sseSubscribers tracks all active SSE connections. Each subscriber gets a
	// buffered channel; slow consumers are dropped (non-blocking send).
	sseSubscribers   map[chan SSEEvent]sseScope
	sseSubscribersMu sync.RWMutex

	// runtimes owns every project's executor, store, shell manager and file
	// watchers. exec, store, flakeWatcher and shellManager are aliases for the
	// current project's runtime, kept for handlers that don't yet resolve
	// their project per request (ADR 0005).
	runtimes *runtimeRegistry

	// flakeWatcher runs `nix eval` on .nix file changes to keep the cached
	// stackpanelConfig and stackpanelPackages up to date without a full rebuild.
	flakeWatcher *FlakeWatcher

	// shellManager tracks whether the devshell is stale (nix files changed
	// since last build) and handles rebuild orchestration.
	shellManager *ShellManager

	projectSwitchMu sync.Mutex

	done     chan struct{} // closed by Stop
	stopOnce sync.Once
}

// New creates a new server instance, wiring up project detection, JWT auth,
// file watchers, and all HTTP routes. The server can start without a project
// (headless mode) and have one opened later via /api/project/open.
func New(cfg *config.Config) (*Server, error) {
	// Initialize project manager
	projectMgr, err := project.NewManager(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to create project manager: %w", err)
	}

	// Project resolution order: env var > auto-detect from cwd > saved state.
	// This allows `stack agent` to "just work" from a project directory.
	if cfg.ProjectRoot == "" {
		if proj, err := projectMgr.AutoRegister(); err != nil {
			log.Warn().Err(err).Msg("Failed to auto-register project")
		} else if proj != nil {
			cfg.ProjectRoot = proj.Path
			log.Info().
				Str("path", proj.Path).
				Str("name", proj.Name).
				Msg("Auto-registered current project")
		}
	} else {
		// ProjectRoot was set from environment, register it with the project manager
		if proj, err := projectMgr.OpenProject(cfg.ProjectRoot); err != nil {
			log.Warn().
				Str("path", cfg.ProjectRoot).
				Err(err).
				Msg("Failed to register project from environment")
		} else {
			log.Info().
				Str("path", proj.Path).
				Str("name", proj.Name).
				Msg("Registered project from environment")
		}
	}

	// Check if we have a current project from saved state (if not auto-detected)
	if cfg.ProjectRoot == "" {
		if currentPath := projectMgr.CurrentProjectPath(); currentPath != "" {
			// Validate the saved project still exists and is valid
			if err := project.QuickValidate(currentPath); err != nil {
				log.Warn().
					Str("path", currentPath).
					Err(err).
					Msg("Saved project is no longer valid, clearing")
				_ = projectMgr.CloseProject()
			} else {
				// Use the saved project
				cfg.ProjectRoot = currentPath
				log.Info().
					Str("path", currentPath).
					Msg("Restored project from saved state")
			}
		}
	}

	pairTmpl, err := template.ParseFS(templatesFS, "templates/pair.html")
	if err != nil {
		return nil, fmt.Errorf("failed to parse pair template: %w", err)
	}

	// Initialize JWT manager for token auth
	jwtMgr, err := NewJWTManagerWithOptions(JWTManagerOptions{
		TestPairingToken: cfg.TestPairingToken,
		IdentityPath:     cfg.IdentityPath,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create JWT manager: %w", err)
	}

	s := &Server{
		config:         cfg,
		httpServer:     nil,
		projectMgr:     projectMgr,
		jwtManager:     jwtMgr,
		pairTemplate:   pairTmpl,
		sseSubscribers: make(map[chan SSEEvent]sseScope),
		done:           make(chan struct{}),
	}
	s.runtimes = newRuntimeRegistry(s)

	// Create the current project's runtime (executor, store, shell manager);
	// its watchers start with the server.
	if err := s.reinitializeExecutor(); err != nil {
		return nil, err
	}

	mux := http.NewServeMux()

	// Route registration: endpoints are layered with middleware:
	//   withCORS -> requireAuth -> requireProject -> handler
	// Public endpoints skip auth/project. Project management endpoints skip requireProject
	// since they're used to select which project to work with.

	// Public: no auth needed. CORS enabled so the web UI can health-check before pairing.
	mux.HandleFunc("/health", s.withCORS(s.handleHealth))
	mux.HandleFunc("/status", s.withCORS(s.handleStatus))
	mux.HandleFunc(
		"/pair",
		s.handlePair,
	) // No CORS — served as a standalone page in a popup
	mux.HandleFunc("/pair/redeem", s.withCORS(s.handlePairRedeem))
	mux.HandleFunc("/studio", s.handleStudio)
	mux.HandleFunc("/api/setup/ready", s.withCORS(s.requireAuth(s.handleSetupReady)))

	// Token validation endpoint (requires auth but no project)
	mux.HandleFunc("/api/auth/validate", s.withCORS(s.requireAuth(s.handleValidateToken)))

	// Project management endpoints - list and current are public for UI discovery
	mux.HandleFunc("/api/project/current", s.withCORS(s.handleProjectCurrent))
	mux.HandleFunc("/api/project/list", s.withCORS(s.handleProjectList))
	// These require auth since they modify state
	mux.HandleFunc("/api/project/open", s.withCORS(s.requireAuth(s.handleProjectOpen)))
	mux.HandleFunc("/api/project/close", s.withCORS(s.requireAuth(s.handleProjectClose)))
	mux.HandleFunc(
		"/api/project/validate",
		s.withCORS(s.requireAuth(s.handleProjectValidate)),
	)
	mux.HandleFunc(
		"/api/project/remove",
		s.withCORS(s.requireAuth(s.handleProjectRemove)),
	)

	// HTTP API (used by apps/web fallback client and by other tools)
	// These require a project to be open
	mux.HandleFunc("/api/exec", s.withCORS(s.requireAuth(s.requireProject(s.handleExec))))
	mux.HandleFunc(
		"/api/nix/eval",
		s.withCORS(s.requireAuth(s.requireProject(s.handleNixEval))),
	)
	mux.HandleFunc(
		"/api/nix/generate",
		s.withCORS(s.requireAuth(s.requireProject(s.handleNixGenerate))),
	)
	mux.HandleFunc(
		"/api/nix/config",
		s.withCORS(s.requireAuth(s.requireProject(s.handleNixConfig))),
	)
	mux.HandleFunc(
		"/api/nix/files",
		s.withCORS(s.requireAuth(s.requireProject(s.handleNixFiles))),
	)
	mux.HandleFunc(
		"/api/nix/data",
		s.withCORS(s.requireAuth(s.requireProject(s.handleNixData))),
	)
	mux.HandleFunc(
		"/api/nix/data/list",
		s.withCORS(s.requireAuth(s.requireProject(s.handleNixDataList))),
	)
	mux.HandleFunc(
		"/api/apps/links",
		s.withCORS(s.requireAuth(s.requireProject(s.handleAppVariableLinks))),
	)
	mux.HandleFunc(
		"/api/files",
		s.withCORS(s.requireAuth(s.requireProject(s.handleFiles))),
	)
	mux.HandleFunc(
		"/api/files/list",
		s.withCORS(s.requireAuth(s.requireProject(s.handleFilesList))),
	)
	mux.HandleFunc(
		"/api/scripts/source",
		s.withCORS(s.requireAuth(s.requireProject(s.handleScriptSource))),
	)
	mux.HandleFunc(
		"/api/secrets/set",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsSet))),
	)

	// Secret management endpoints (dispatch to agenix or chamber based on backend)
	mux.HandleFunc(
		"/api/secrets/write",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsWriteDispatch))),
	)
	mux.HandleFunc(
		"/api/secrets/read",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsReadDispatch))),
	)
	mux.HandleFunc(
		"/api/secrets/delete",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsDeleteDispatch))),
	)
	mux.HandleFunc(
		"/api/secrets/list",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsListDispatch))),
	)
	mux.HandleFunc(
		"/api/secrets/identity",
		s.withCORS(s.requireAuth(s.requireProject(s.handleAgeIdentity))),
	)
	mux.HandleFunc(
		"/api/secrets/sops-age-keys/status",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSopsAgeKeysStatus))),
	)
	mux.HandleFunc(
		"/api/secrets/sops-age-keys/validate-source",
		s.withCORS(s.requireAuth(s.requireProject(s.handleValidateSopsAgeKeySource))),
	)
	mux.HandleFunc(
		"/api/secrets/kms",
		s.withCORS(s.requireAuth(s.requireProject(s.handleKMSConfig))),
	)
	mux.HandleFunc(
		"/api/secrets/backend",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsBackend))),
	)

	// SOPS secret management endpoints (per-environment YAML files)
	mux.HandleFunc(
		"/api/sops/read",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsRead))),
	)
	mux.HandleFunc(
		"/api/sops/write",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsWrite))),
	)
	mux.HandleFunc(
		"/api/sops/delete",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsDelete))),
	)
	mux.HandleFunc(
		"/api/sops/list",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsList))),
	)

	// Group-based secrets management (SOPS files per access control group)
	mux.HandleFunc(
		"/api/secrets/group/write",
		s.withCORS(s.requireAuth(s.requireProject(s.handleGroupSecretWrite))),
	)
	mux.HandleFunc(
		"/api/secrets/group/read",
		s.withCORS(s.requireAuth(s.requireProject(s.handleGroupSecretRead))),
	)
	mux.HandleFunc(
		"/api/secrets/group/delete",
		s.withCORS(s.requireAuth(s.requireProject(s.handleGroupSecretDelete))),
	)
	mux.HandleFunc(
		"/api/secrets/group/list",
		s.withCORS(s.requireAuth(s.requireProject(s.handleGroupSecretsList))),
	)

	// Recipients management (AGE public keys for team access)
	mux.HandleFunc(
		"/api/secrets/recipients",
		s.withCORS(s.requireAuth(s.requireProject(s.handleRecipientsRoute))),
	)

	// Rekey workflow status and secrets verification
	mux.HandleFunc(
		"/api/secrets/rekey-workflow",
		s.withCORS(s.requireAuth(s.requireProject(s.handleRekeyWorkflowStatus))),
	)
	mux.HandleFunc(
		"/api/secrets/verify",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSecretsVerify))),
	)

	// Security status endpoints (AWS session and certificate status)
	mux.HandleFunc(
		"/api/security/status",
		s.withCORS(s.requireAuth(s.handleSecurityStatus)),
	)
	mux.HandleFunc("/api/security/aws", s.withCORS(s.requireAuth(s.handleAWSStatus)))
	mux.HandleFunc(
		"/api/security/certificate",
		s.withCORS(s.requireAuth(s.handleCertificateStatus)),
	)

	// Nixpkgs package search and installed packages
	mux.HandleFunc(
		"/api/nixpkgs/search",
		s.withCORS(s.requireAuth(s.handleNixpkgsSearch)),
	)
	mux.HandleFunc(
		"/api/nixpkgs/installed",
		s.withCORS(s.requireAuth(s.handleInstalledPackages)),
	)

	// SST infrastructure management endpoints
	mux.HandleFunc(
		"/api/sst/config",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSSTConfig))),
	)
	mux.HandleFunc(
		"/api/sst/status",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSSTStatus))),
	)
	mux.HandleFunc(
		"/api/sst/deploy",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSSTDeploy))),
	)
	mux.HandleFunc(
		"/api/sst/outputs",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSSTOutputs))),
	)
	mux.HandleFunc(
		"/api/sst/resources",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSSTResources))),
	)
	mux.HandleFunc(
		"/api/sst/remove",
		s.withCORS(s.requireAuth(s.requireProject(s.handleSSTRemove))),
	)

	// Process-compose process management endpoints
	mux.HandleFunc(
		"/api/process-compose/processes",
		s.withCORS(s.requireAuth(s.requireProject(s.handleProcessComposeProcesses))),
	)
	mux.HandleFunc(
		"/api/process-compose/project/state",
		s.withCORS(s.requireAuth(s.requireProject(s.handleProcessComposeProjectState))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/info/",
		s.withCORS(s.requireAuth(s.requireProject(s.handleProcessComposeProcessInfo))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/ports/",
		s.withCORS(s.requireAuth(s.requireProject(s.handleProcessComposeProcessPorts))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/logs/",
		s.withCORS(s.requireAuth(s.requireProject(s.handleProcessComposeProcessLogs))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/start/",
		s.withCORS(s.requireAuth(s.requireProject(s.handleProcessComposeStart))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/stop/",
		s.withCORS(s.requireAuth(s.requireProject(s.handleProcessComposeStop))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/restart/",
		s.withCORS(s.requireAuth(s.requireProject(s.handleProcessComposeRestart))),
	)
	mux.HandleFunc(
		"/api/process-compose/logs/ws",
		s.withCORS(s.handleProcessComposeLogsWS),
	) // WebSocket, no auth required for upgrade

	// Healthchecks endpoint for module health status
	mux.HandleFunc(
		"/api/healthchecks",
		s.withCORS(s.requireAuth(s.requireProject(s.handleHealthchecks))),
	)

	// Connect-RPC: proto-generated typed API that runs alongside the REST endpoints.
	// The web UI uses this via @connectrpc/connect-web for type-safe RPC calls.
	agentService := NewAgentServiceServer(s)
	path, handler := gopbconnect.NewAgentServiceHandler(agentService)
	mux.Handle(path, s.withCORS(s.requireAuth(handler.ServeHTTP)))

	// v1 Connect services (ADR 0004). They replace the REST endpoints and the
	// AgentService above one domain at a time.
	s.mountV1(mux)
	s.mountModuleCapabilities(mux)

	// SSE endpoint for real-time config updates
	mux.HandleFunc("/api/events", s.withCORS(s.requireAuth(s.handleSSE)))

	s.httpServer = &http.Server{
		Addr:    fmt.Sprintf("%s:%d", cfg.BindAddress, cfg.Port),
		Handler: s.withLogging(guardModuleCapabilityPaths(mux.ServeHTTP)),
	}

	projectInfo := cfg.ProjectRoot
	if projectInfo == "" {
		projectInfo = "(no project selected)"
	}

	bindMode := "loopback only"
	if cfg.BindAddress == "0.0.0.0" {
		bindMode = "all interfaces (remote access enabled)"
	}

	log.Info().
		Str("addr", s.httpServer.Addr).
		Str("project_root", projectInfo).
		Msgf("Agent server configured (%s)", bindMode)

	return s, nil
}

// Start starts the project runtimes' watchers and begins serving requests.
func (s *Server) Start() error {
	s.runtimes.startWatching()
	// Refresh the current-project aliases now that its watchers exist.
	if err := s.reinitializeExecutor(); err != nil {
		log.Warn().Err(err).Msg("Failed to prepare the current project's runtime")
	}
	go s.evictIdleRuntimes()

	return s.httpServer.ListenAndServe()
}

// Stop gracefully shuts down the server.
func (s *Server) Stop() {
	s.stopOnce.Do(func() { close(s.done) })
	s.runtimes.stopAll()
	if s.httpServer != nil {
		_ = s.httpServer.Close()
	}
}

// evictIdleRuntimes periodically stops the watchers of projects that are no
// longer used, keeping the current project's runtime.
func (s *Server) evictIdleRuntimes() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.runtimes.evictIdle(runtimeIdleTimeout, s.config.ProjectRoot)
		case <-s.done:
			return
		}
	}
}

// requireProject is middleware that ensures a project is resolved and open
// before handling legacy REST requests. It honors the X-Stackpanel-Project
// header and ?project= query parameter so the global multi-project daemon
// automatically activates the requested repository on demand.
// Returns 428 Precondition Required only when no project can be resolved.
func (s *Server) requireProject(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Setup verification evaluates the session's repository directly without
		// needing a single global current project.
		if r.URL.Path == "/api/nix/config" && r.Method == http.MethodGet &&
			strings.TrimSpace(r.URL.Query().Get("setup")) != "" {
			next(w, r)
			return
		}

		projectID := strings.TrimSpace(r.Header.Get(projectHeader))
		if projectID == "" {
			projectID = strings.TrimSpace(r.URL.Query().Get("project"))
		}

		if s.projectMgr != nil && (projectID != "" || s.config.ProjectRoot == "") {
			if root, err := s.resolveProjectRoot(projectID); err == nil && root != "" {
				s.projectSwitchMu.Lock()
				if filepath.Clean(s.config.ProjectRoot) != filepath.Clean(root) {
					s.config.ProjectRoot = root
					if s.runtimes != nil {
						if err := s.reinitializeExecutor(); err != nil {
							log.Warn().Err(err).Str("project_root", root).Msg("Failed to activate project runtime for REST request")
						}
					}
				}
				s.projectSwitchMu.Unlock()
			}
		}

		if s.config.ProjectRoot == "" {
			s.writeAPI(w, http.StatusPreconditionRequired, map[string]any{
				"error":   "no_project",
				"message": "No project is currently open. Use /api/project/open to select a project.",
			})
			return
		}
		next(w, r)
	}
}

// reinitializeExecutor points the current-project aliases (exec, store,
// shellManager, flakeWatcher) at the registry's runtime for
// s.config.ProjectRoot, creating it on first use. Switching back to a recently
// used project reuses its runtime rather than starting duplicate watchers.
func (s *Server) reinitializeExecutor() error {
	if s.config.ProjectRoot == "" {
		s.exec, s.store, s.shellManager, s.flakeWatcher = nil, nil, nil, nil
		return nil
	}

	rt, err := s.runtimes.get(s.config.ProjectRoot)
	if err != nil {
		return err
	}
	s.exec, s.store, s.shellManager, s.flakeWatcher = rt.exec, rt.store, rt.shell, rt.flake
	return nil
}
