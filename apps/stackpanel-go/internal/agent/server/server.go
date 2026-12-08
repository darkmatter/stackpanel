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
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/darkmatter/stackpanel/packages/proto/gen/gopb/gopbconnect"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/config"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/project"
	sharedexec "github.com/darkmatter/stackpanel/stackpanel-go/pkg/exec"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixdata"
	"github.com/rs/zerolog/log"
)

// Server is the main agent server that runs on localhost (default :9876).
// It serves multiple registered projects concurrently by scoping each request
// to its resolved projectRuntime while keeping an optional default/current
// project for legacy header-less callers.
//
// All shared synchronization state is held behind pointers so request-scoped
// shallow copies created by forRuntime never copy locks.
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
	pairReturns  *pairReturnStore

	// sse tracks all active SSE connections. Each subscriber gets a
	// buffered channel; slow consumers are dropped (non-blocking send).
	sse *sseHub

	// runtimes owns every project's executor, store, shell manager and file
	// watchers. exec, store, flakeWatcher and shellManager are either the
	// current project's aliases on the root Server or bound to a specific
	// project on a request-scoped copy created by forRuntime (ADR 0005).
	runtimes *runtimeRegistry

	// flakeWatcher runs `nix eval` on .nix file changes to keep the cached
	// stackpanelConfig and stackpanelPackages up to date without a full rebuild.
	flakeWatcher *FlakeWatcher

	// shellManager tracks whether the devshell is stale (nix files changed
	// since last build) and handles rebuild orchestration.
	shellManager *ShellManager

	// currentMu guards mutations to the root Server's current-project fields
	// (config.ProjectRoot, exec, store, flakeWatcher, shellManager). Nil on
	// immutable request-scoped copies.
	currentMu *sync.RWMutex

	done     chan struct{} // closed by Stop
	stopOnce *sync.Once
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
		config:       cfg,
		httpServer:   nil,
		projectMgr:   projectMgr,
		jwtManager:   jwtMgr,
		pairTemplate: pairTmpl,
		pairReturns:  &pairReturnStore{},
		sse:          newSSEHub(),
		currentMu:    &sync.RWMutex{},
		done:         make(chan struct{}),
		stopOnce:     &sync.Once{},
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
	// Each handler runs against a per-request project-scoped Server view.
	mux.HandleFunc("/api/exec", s.withCORS(s.requireAuth(s.requireProject((*Server).handleExec))))
	mux.HandleFunc(
		"/api/nix/eval",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleNixEval))),
	)
	mux.HandleFunc(
		"/api/nix/generate",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleNixGenerate))),
	)
	mux.HandleFunc(
		"/api/nix/config",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleNixConfig))),
	)
	mux.HandleFunc(
		"/api/nix/files",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleNixFiles))),
	)
	mux.HandleFunc(
		"/api/nix/data",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleNixData))),
	)
	mux.HandleFunc(
		"/api/nix/data/list",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleNixDataList))),
	)
	mux.HandleFunc(
		"/api/apps/links",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleAppVariableLinks))),
	)
	mux.HandleFunc(
		"/api/files",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleFiles))),
	)
	mux.HandleFunc(
		"/api/files/list",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleFilesList))),
	)
	mux.HandleFunc(
		"/api/scripts/source",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleScriptSource))),
	)
	mux.HandleFunc(
		"/api/secrets/set",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsSet))),
	)

	// Secret management endpoints (dispatch to agenix or chamber based on backend)
	mux.HandleFunc(
		"/api/secrets/write",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsWriteDispatch))),
	)
	mux.HandleFunc(
		"/api/secrets/read",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsReadDispatch))),
	)
	mux.HandleFunc(
		"/api/secrets/delete",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsDeleteDispatch))),
	)
	mux.HandleFunc(
		"/api/secrets/list",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsListDispatch))),
	)
	mux.HandleFunc(
		"/api/secrets/identity",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleAgeIdentity))),
	)
	mux.HandleFunc(
		"/api/secrets/sops-age-keys/status",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSopsAgeKeysStatus))),
	)
	mux.HandleFunc(
		"/api/secrets/sops-age-keys/validate-source",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleValidateSopsAgeKeySource))),
	)
	mux.HandleFunc(
		"/api/secrets/kms",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleKMSConfig))),
	)
	mux.HandleFunc(
		"/api/secrets/backend",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsBackend))),
	)

	// SOPS secret management endpoints (per-environment YAML files)
	mux.HandleFunc(
		"/api/sops/read",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsRead))),
	)
	mux.HandleFunc(
		"/api/sops/write",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsWrite))),
	)
	mux.HandleFunc(
		"/api/sops/delete",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsDelete))),
	)
	mux.HandleFunc(
		"/api/sops/list",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsList))),
	)

	// Group-based secrets management (SOPS files per access control group)
	mux.HandleFunc(
		"/api/secrets/group/write",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleGroupSecretWrite))),
	)
	mux.HandleFunc(
		"/api/secrets/group/read",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleGroupSecretRead))),
	)
	mux.HandleFunc(
		"/api/secrets/group/delete",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleGroupSecretDelete))),
	)
	mux.HandleFunc(
		"/api/secrets/group/list",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleGroupSecretsList))),
	)

	// Recipients management (AGE public keys for team access)
	mux.HandleFunc(
		"/api/secrets/recipients",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleRecipientsRoute))),
	)

	// Rekey workflow status and secrets verification
	mux.HandleFunc(
		"/api/secrets/rekey-workflow",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleRekeyWorkflowStatus))),
	)
	mux.HandleFunc(
		"/api/secrets/verify",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSecretsVerify))),
	)

	// Security status endpoints (AWS session and certificate status)
	mux.HandleFunc(
		"/api/security/status",
		s.withCORS(s.requireAuth(s.withOptionalProject((*Server).handleSecurityStatus))),
	)
	mux.HandleFunc(
		"/api/security/aws",
		s.withCORS(s.requireAuth(s.withOptionalProject((*Server).handleAWSStatus))),
	)
	mux.HandleFunc(
		"/api/security/certificate",
		s.withCORS(s.requireAuth(s.withOptionalProject((*Server).handleCertificateStatus))),
	)

	// Nixpkgs package search and installed packages
	mux.HandleFunc(
		"/api/nixpkgs/search",
		s.withCORS(s.requireAuth(s.withOptionalProject((*Server).handleNixpkgsSearch))),
	)
	mux.HandleFunc(
		"/api/nixpkgs/installed",
		s.withCORS(s.requireAuth(s.withOptionalProject((*Server).handleInstalledPackages))),
	)

	// SST infrastructure management endpoints
	mux.HandleFunc(
		"/api/sst/config",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSSTConfig))),
	)
	mux.HandleFunc(
		"/api/sst/status",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSSTStatus))),
	)
	mux.HandleFunc(
		"/api/sst/deploy",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSSTDeploy))),
	)
	mux.HandleFunc(
		"/api/sst/outputs",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSSTOutputs))),
	)
	mux.HandleFunc(
		"/api/sst/resources",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSSTResources))),
	)
	mux.HandleFunc(
		"/api/sst/remove",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleSSTRemove))),
	)

	// Process-compose process management endpoints
	mux.HandleFunc(
		"/api/process-compose/processes",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleProcessComposeProcesses))),
	)
	mux.HandleFunc(
		"/api/process-compose/project/state",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleProcessComposeProjectState))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/info/",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleProcessComposeProcessInfo))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/ports/",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleProcessComposeProcessPorts))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/logs/",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleProcessComposeProcessLogs))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/start/",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleProcessComposeStart))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/stop/",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleProcessComposeStop))),
	)
	mux.HandleFunc(
		"/api/process-compose/process/restart/",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleProcessComposeRestart))),
	)
	mux.HandleFunc(
		"/api/process-compose/logs/ws",
		s.withCORS(s.withOptionalProject((*Server).handleProcessComposeLogsWS)),
	) // WebSocket, no auth required for upgrade

	// Healthchecks endpoint for module health status
	mux.HandleFunc(
		"/api/healthchecks",
		s.withCORS(s.requireAuth(s.requireProject((*Server).handleHealthchecks))),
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
	if s.stopOnce != nil {
		s.stopOnce.Do(func() { close(s.done) })
	}
	if s.runtimes != nil {
		s.runtimes.stopAll()
	}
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
			s.runtimes.evictIdle(runtimeIdleTimeout, s.currentProjectRoot())
		case <-s.done:
			return
		}
	}
}

func (s *Server) currentProjectRoot() string {
	if s.currentMu != nil {
		s.currentMu.RLock()
		defer s.currentMu.RUnlock()
	}
	if s.config == nil {
		return ""
	}
	return s.config.ProjectRoot
}

func (s *Server) currentProjectSnapshot() (string, *sharedexec.Executor) {
	if s.currentMu != nil {
		s.currentMu.RLock()
		defer s.currentMu.RUnlock()
	}
	if s.config == nil {
		return "", s.exec
	}
	return s.config.ProjectRoot, s.exec
}

// forRuntime returns an immutable request-scoped view of Server bound to rt so
// legacy REST/Connect handlers can run concurrently against different projects
// without mutating or racing on the shared root Server.
func (s *Server) forRuntime(rt *projectRuntime) *Server {
	if rt == nil {
		return s
	}
	var cfg config.Config
	if s.currentMu != nil {
		s.currentMu.RLock()
	}
	if s.config != nil {
		cfg = *s.config
	}
	if s.currentMu != nil {
		s.currentMu.RUnlock()
	}
	cfg.ProjectRoot = rt.root

	var fw *FlakeWatcher
	if s.runtimes != nil {
		s.runtimes.mu.Lock()
		fw = rt.flake
		s.runtimes.mu.Unlock()
	} else {
		fw = rt.flake
	}

	scoped := *s
	scoped.config = &cfg
	scoped.exec = rt.exec
	scoped.store = rt.store
	scoped.flakeWatcher = fw
	scoped.shellManager = rt.shell
	scoped.currentMu = nil
	return &scoped
}

// forRoot returns a request-scoped copy of Server with config.ProjectRoot set
// to root. Used when s.runtimes is nil (e.g., lightweight unit tests).
func (s *Server) forRoot(root string) *Server {
	var cfg config.Config
	if s.currentMu != nil {
		s.currentMu.RLock()
	}
	if s.config != nil {
		cfg = *s.config
	}
	if s.currentMu != nil {
		s.currentMu.RUnlock()
	}
	cfg.ProjectRoot = root

	scoped := *s
	scoped.config = &cfg
	scoped.currentMu = nil
	return &scoped
}

func requestProjectID(r *http.Request) string {
	projectID := strings.TrimSpace(r.Header.Get(projectHeader))
	if projectID == "" {
		projectID = strings.TrimSpace(r.URL.Query().Get("project"))
	}
	return projectID
}

// scopedForRequest resolves projectID (from X-Stackpanel-Project or ?project=)
// and returns a request-scoped Server bound to that project's runtime without
// mutating the shared Server.
func (s *Server) scopedForRequest(projectID string) (*Server, error) {
	var root string
	if s.projectMgr != nil {
		var err error
		root, err = s.resolveProjectRoot(projectID)
		if err != nil {
			return nil, err
		}
	} else {
		if projectID != "" {
			return nil, connect.NewError(
				connect.CodeNotFound,
				fmt.Errorf("unknown project %q", projectID),
			)
		}
		root = s.currentProjectRoot()
		if root == "" {
			return nil, connect.NewError(
				connect.CodeFailedPrecondition,
				errors.New("no project selected: send "+projectHeader+" or open a project"),
			)
		}
	}

	if s.runtimes == nil {
		return s.forRoot(root), nil
	}
	rt, err := s.runtimes.get(root)
	if err != nil {
		return nil, connect.NewError(
			connect.CodeInternal,
			fmt.Errorf("start project runtime: %w", err),
		)
	}
	return s.forRuntime(rt), nil
}

func (s *Server) writeProjectResolveError(w http.ResponseWriter, projectID string, err error) {
	switch connect.CodeOf(err) {
	case connect.CodeNotFound:
		s.writeAPI(w, http.StatusNotFound, map[string]any{
			"error":   "project_not_found",
			"message": err.Error(),
		})
	case connect.CodeFailedPrecondition:
		if projectID == "" {
			s.writeAPI(w, http.StatusPreconditionRequired, map[string]any{
				"error":   "no_project",
				"message": "No project is currently open. Use /api/project/open to select a project.",
			})
			return
		}
		s.writeAPI(w, http.StatusPreconditionRequired, map[string]any{
			"error":   "project_not_usable",
			"message": err.Error(),
		})
	default:
		s.writeAPIError(w, http.StatusInternalServerError, err.Error())
	}
}

// requireProject resolves the request's project (via X-Stackpanel-Project
// header, ?project= query param, current project, or default project) and
// invokes next with an isolated per-request *Server bound to that project's
// runtime. Returns 404 for unknown project IDs or 428 when no usable project
// can be resolved.
func (s *Server) requireProject(
	next func(*Server, http.ResponseWriter, *http.Request),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Setup verification evaluates the session's repository directly without
		// needing a single global current project.
		if r.URL.Path == "/api/nix/config" && r.Method == http.MethodGet &&
			strings.TrimSpace(r.URL.Query().Get("setup")) != "" {
			next(s, w, r)
			return
		}

		projectID := requestProjectID(r)
		scoped, err := s.scopedForRequest(projectID)
		if err != nil {
			s.writeProjectResolveError(w, projectID, err)
			return
		}
		next(scoped, w, r)
	}
}

// withOptionalProject scopes the handler to the requested/current/default
// project when one is available, and falls back to the unscoped server when no
// project is selected. If the caller explicitly requested a project ID that
// cannot be resolved, the request fails rather than falling back silently.
func (s *Server) withOptionalProject(
	next func(*Server, http.ResponseWriter, *http.Request),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		projectID := requestProjectID(r)
		scoped, err := s.scopedForRequest(projectID)
		if err == nil && scoped != nil {
			next(scoped, w, r)
			return
		}
		if projectID != "" && err != nil {
			s.writeProjectResolveError(w, projectID, err)
			return
		}
		next(s, w, r)
	}
}

// setCurrentProject updates the root Server's current project and refreshes
// its legacy aliases (exec, store, shellManager, flakeWatcher) from the
// runtime registry.
func (s *Server) setCurrentProject(root string) (*projectRuntime, error) {
	var rt *projectRuntime
	var fw *FlakeWatcher
	var err error
	if root != "" && s.runtimes != nil {
		rt, err = s.runtimes.get(root)
		if rt != nil {
			s.runtimes.mu.Lock()
			fw = rt.flake
			s.runtimes.mu.Unlock()
		}
	}

	if s.currentMu != nil {
		s.currentMu.Lock()
		defer s.currentMu.Unlock()
	}
	if s.config != nil {
		s.config.ProjectRoot = root
	}
	if rt != nil {
		s.exec, s.store, s.shellManager, s.flakeWatcher = rt.exec, rt.store, rt.shell, fw
	} else if root == "" {
		s.exec, s.store, s.shellManager, s.flakeWatcher = nil, nil, nil, nil
	}
	return rt, err
}

// reinitializeExecutor points the current-project aliases (exec, store,
// shellManager, flakeWatcher) at the registry's runtime for
// s.config.ProjectRoot, creating it on first use. Switching back to a recently
// used project reuses its runtime rather than starting duplicate watchers.
func (s *Server) reinitializeExecutor() error {
	_, err := s.setCurrentProject(s.currentProjectRoot())
	return err
}
