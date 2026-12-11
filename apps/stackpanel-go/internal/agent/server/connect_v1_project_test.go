package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	gopb "github.com/darkmatter/stackpanel/packages/proto/gen/gopb"
	agentv1 "github.com/darkmatter/stackpanel/packages/proto/gen/gopb/stackpanel/agent/v1"
	"github.com/darkmatter/stackpanel/packages/proto/gen/gopb/stackpanel/agent/v1/agentv1connect"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/config"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/project"
	sharedexec "github.com/darkmatter/stackpanel/stackpanel-go/pkg/exec"
)

// TestProjectInterceptorRunsRequestsAgainstTheResolvedProject mounts
// ShellService behind the project interceptor. Each fake runtime reports its
// own root as a changed file, so the response shows which project ran.
func TestProjectInterceptorRunsRequestsAgainstTheResolvedProject(t *testing.T) {
	registry, _ := newTestRegistry()
	scope := projectInterceptor{
		runtimes: registry,
		resolve: func(id string) (string, error) {
			switch id {
			case "":
				return "/p/current", nil
			case "other":
				return "/p/other", nil
			default:
				return "", connect.NewError(connect.CodeNotFound, fmt.Errorf("unknown project %q", id))
			}
		},
	}
	shells := map[string]devshell{}
	svc := shellService{shellFor: func(ctx context.Context) devshell {
		root := runtimeFor(ctx).root
		if shells[root] == nil {
			shells[root] = &fakeShell{status: ShellStatus{ChangedFiles: []string{root}}}
		}
		return shells[root]
	}}

	mux := http.NewServeMux()
	mux.Handle(agentv1connect.NewShellServiceHandler(svc, connect.WithInterceptors(scope)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	client := agentv1connect.NewShellServiceClient(srv.Client(), srv.URL)

	status := func(projectID string) (string, error) {
		req := connect.NewRequest(&agentv1.GetShellStatusRequest{})
		if projectID != "" {
			req.Header().Set(projectHeader, projectID)
		}
		res, err := client.GetShellStatus(context.Background(), req)
		if err != nil {
			return "", err
		}
		return res.Msg.GetChangedFiles()[0], nil
	}

	if got, err := status(""); err != nil || got != "/p/current" {
		t.Errorf("no header: got %q, %v; want the current project", got, err)
	}
	if got, err := status("other"); err != nil || got != "/p/other" {
		t.Errorf("header other: got %q, %v; want /p/other", got, err)
	}
	if _, err := status("missing"); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("unknown project: code %v, want NotFound", connect.CodeOf(err))
	}
	if n := len(registry.runtimes); n != 2 {
		t.Errorf("registry holds %d runtimes, want one per resolved project", n)
	}
}

func TestResolveProjectRootFallsBackToCurrentThenDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	mgr, err := project.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := mgr.UserConfigManager()
	def, err := registry.AddProject(filepath.Join(t.TempDir(), "default"), "")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{config: &config.Config{}, projectMgr: mgr}

	if _, err := s.resolveProjectRoot(""); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("nothing selected: code %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := s.resolveProjectRoot("no-such-id"); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("unknown id: code %v, want NotFound", connect.CodeOf(err))
	}

	if err := registry.SetDefaultProject(def.Path); err != nil {
		t.Fatal(err)
	}
	if got, err := s.resolveProjectRoot(""); err != nil || got != def.Path {
		t.Errorf("no header, default set: got %q, %v; want %q", got, err, def.Path)
	}

	s.config.ProjectRoot = "/p/current"
	if got, err := s.resolveProjectRoot(""); err != nil || got != "/p/current" {
		t.Errorf("no header, current set: got %q, %v; want the current project first", got, err)
	}
}

func TestRequireProjectScopesPerRequestWithoutMutatingServer(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	repoA := createMinimalStackpanelRepo(t, home, ".stackpanel-rest-a-*")
	repoB := createMinimalStackpanelRepo(t, home, ".stackpanel-rest-b-*")

	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	mgr, err := project.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projA, err := mgr.UserConfigManager().AddProject(repoA, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	projB, err := mgr.UserConfigManager().AddProject(repoB, "beta")
	if err != nil {
		t.Fatal(err)
	}

	s := &Server{
		config:    &config.Config{},
		projectMgr: mgr,
		currentMu: &sync.RWMutex{},
		sse:       newSSEHub(),
	}
	s.runtimes = newRuntimeRegistry(s)
	s.runtimes.create = func(root string) (*projectRuntime, error) {
		ex, err := sharedexec.NewWithoutDevshell(root, nil)
		if err != nil {
			return nil, err
		}
		return s.newProjectRuntime(root, ex), nil
	}
	s.runtimes.watch = func(*projectRuntime) error { return nil }

	var seenRoot string
	handler := s.requireProject(func(scoped *Server, w http.ResponseWriter, r *http.Request) {
		seenRoot = scoped.config.ProjectRoot
		w.WriteHeader(http.StatusOK)
	})

	// Without project header/query and no default, returns 428 with success: false.
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/api/healthchecks", nil))
	if rec.Code != http.StatusPreconditionRequired || seenRoot != "" {
		t.Fatalf("without project header: code=%d seenRoot=%q, want 428", rec.Code, seenRoot)
	}
	var errBody struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatalf("unmarshal 428 response: %v (body=%s)", err, rec.Body.String())
	}
	if errBody.Success || errBody.Error == "" {
		t.Fatalf("428 envelope = %+v, want success=false with non-empty error", errBody)
	}

	// Unknown explicit project ID returns 404 with success: false.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/healthchecks", nil)
	req.Header.Set("X-Stackpanel-Project", "does-not-exist")
	handler(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown project header: code=%d, want 404", rec.Code)
	}
	errBody = struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatalf("unmarshal 404 response: %v (body=%s)", err, rec.Body.String())
	}
	if errBody.Success || errBody.Error == "" {
		t.Fatalf("404 envelope = %+v, want success=false with non-empty error", errBody)
	}
	// Valid X-Stackpanel-Project scopes the request without mutating parent Server.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/healthchecks", nil)
	req.Header.Set("X-Stackpanel-Project", projA.ID)
	handler(rec, req)
	if rec.Code != http.StatusOK || seenRoot != repoA {
		t.Fatalf("with project header: code=%d seenRoot=%q, want 200 and %q", rec.Code, seenRoot, repoA)
	}
	if s.config.ProjectRoot != "" {
		t.Fatalf("parent Server.config.ProjectRoot mutated to %q, want empty", s.config.ProjectRoot)
	}

	// Query param ?project= also scopes the request.
	rec = httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/api/healthchecks?project="+projB.ID, nil))
	if rec.Code != http.StatusOK || seenRoot != repoB {
		t.Fatalf("with project query: code=%d seenRoot=%q, want 200 and %q", rec.Code, seenRoot, repoB)
	}
	if s.config.ProjectRoot != "" {
		t.Fatalf("parent Server.config.ProjectRoot mutated to %q, want empty", s.config.ProjectRoot)
	}
}

func TestLegacyRESTConcurrentMultiProjectIsolation(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	repoA := createMinimalStackpanelRepo(t, home, ".stackpanel-conc-a-*")
	repoB := createMinimalStackpanelRepo(t, home, ".stackpanel-conc-b-*")
	if err := os.WriteFile(filepath.Join(repoA, "marker.txt"), []byte("from-repo-a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoB, "marker.txt"), []byte("from-repo-b"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	mgr, err := project.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projA, err := mgr.UserConfigManager().AddProject(repoA, "repo-a")
	if err != nil {
		t.Fatal(err)
	}
	projB, err := mgr.UserConfigManager().AddProject(repoB, "repo-b")
	if err != nil {
		t.Fatal(err)
	}

	s := &Server{
		config:     &config.Config{},
		projectMgr: mgr,
		currentMu:  &sync.RWMutex{},
		sse:        newSSEHub(),
	}
	s.runtimes = newRuntimeRegistry(s)
	s.runtimes.create = func(root string) (*projectRuntime, error) {
		ex, err := sharedexec.NewWithoutDevshell(root, nil)
		if err != nil {
			return nil, err
		}
		return s.newProjectRuntime(root, ex), nil
	}
	s.runtimes.watch = func(*projectRuntime) error { return nil }

	filesHandler := s.requireProject((*Server).handleFiles)
	agentSvc := NewAgentServiceServer(s)

	var wg sync.WaitGroup
	errCh := make(chan error, 80)
	for range 20 {
		for _, tc := range []struct {
			id, wantRoot, wantName, wantContent string
		}{
			{projA.ID, repoA, "repo-a", "from-repo-a"},
			{projB.ID, repoB, "repo-b", "from-repo-b"},
		} {
			wg.Add(2)
			go func() {
				defer wg.Done()
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/files?path=marker.txt", nil)
				req.Header.Set(projectHeader, tc.id)
				filesHandler(rec, req)
				if rec.Code != http.StatusOK {
					errCh <- fmt.Errorf("/api/files %s: status %d", tc.id, rec.Code)
					return
				}
				var body struct {
					Data struct {
						Content string `json:"content"`
					} `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					errCh <- err
					return
				}
				if body.Data.Content != tc.wantContent {
					errCh <- fmt.Errorf("/api/files %s: got %q, want %q", tc.id, body.Data.Content, tc.wantContent)
				}
			}()
			go func() {
				defer wg.Done()
				req := connect.NewRequest(&gopb.GetProjectRequest{})
				req.Header().Set(projectHeader, tc.id)
				resp, err := agentSvc.GetProject(context.Background(), req)
				if err != nil {
					errCh <- fmt.Errorf("GetProject %s: %v", tc.id, err)
					return
				}
				if resp.Msg.GetProject().GetPath() != tc.wantRoot || resp.Msg.GetProject().GetName() != tc.wantName {
					errCh <- fmt.Errorf("GetProject %s: got (%q, %q), want (%q, %q)",
						tc.id, resp.Msg.GetProject().GetPath(), resp.Msg.GetProject().GetName(), tc.wantRoot, tc.wantName)
				}
			}()
		}
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if s.currentProjectRoot() != "" {
		t.Errorf("parent server ProjectRoot mutated to %q", s.currentProjectRoot())
	}
}

func TestWithOptionalProjectBehavior(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	repo := createMinimalStackpanelRepo(t, home, ".stackpanel-opt-*")

	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	mgr, err := project.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj, err := mgr.UserConfigManager().AddProject(repo, "opt")
	if err != nil {
		t.Fatal(err)
	}

	s := &Server{
		config:     &config.Config{},
		projectMgr: mgr,
		currentMu:  &sync.RWMutex{},
	}

	var gotRoot string
	handler := s.withOptionalProject(func(scoped *Server, w http.ResponseWriter, r *http.Request) {
		gotRoot = scoped.config.ProjectRoot
		w.WriteHeader(http.StatusOK)
	})

	// No project selected and no header: falls through unscoped.
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/api/security/status", nil))
	if rec.Code != http.StatusOK || gotRoot != "" {
		t.Fatalf("unscoped optional: code=%d root=%q, want 200 and empty", rec.Code, gotRoot)
	}

	// Explicit valid project header: scoped to that project.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/security/status", nil)
	req.Header.Set(projectHeader, proj.ID)
	handler(rec, req)
	if rec.Code != http.StatusOK || gotRoot != repo {
		t.Fatalf("scoped optional: code=%d root=%q, want 200 and %q", rec.Code, gotRoot, repo)
	}

	// Explicit unknown project ID: fails closed with 404.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/security/status", nil)
	req.Header.Set(projectHeader, "missing-id")
	handler(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown optional project: code=%d, want 404", rec.Code)
	}
}

func TestProcessComposePortAndCachesAreProjectScoped(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	repoA := createMinimalStackpanelRepo(t, home, ".stackpanel-pc-a-*")
	repoB := createMinimalStackpanelRepo(t, home, ".stackpanel-pc-b-*")

	pcServerA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"name":"svc-a","status":"Running","is_running":true}]}`))
	}))
	defer pcServerA.Close()
	pcServerB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"name":"svc-b","status":"Running","is_running":true}]}`))
	}))
	defer pcServerB.Close()

	portA := mustURLPort(t, pcServerA.URL)
	portB := mustURLPort(t, pcServerB.URL)

	writeStackpanelProfileJSON(t, repoA, portA)
	writeStackpanelProfileJSON(t, repoB, portB)

	t.Setenv("STACKPANEL_USER_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	t.Setenv("STACKPANEL_ROOT", repoA)
	t.Setenv("PC_PORT_NUM", portA)

	mgr, err := project.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projA, err := mgr.UserConfigManager().AddProject(repoA, "pc-a")
	if err != nil {
		t.Fatal(err)
	}
	projB, err := mgr.UserConfigManager().AddProject(repoB, "pc-b")
	if err != nil {
		t.Fatal(err)
	}

	s := &Server{
		config:     &config.Config{},
		projectMgr: mgr,
		currentMu:  &sync.RWMutex{},
	}
	s.runtimes = newRuntimeRegistry(s)
	s.runtimes.create = func(root string) (*projectRuntime, error) {
		ex, err := sharedexec.NewWithoutDevshell(root, nil)
		if err != nil {
			return nil, err
		}
		return s.newProjectRuntime(root, ex), nil
	}
	s.runtimes.watch = func(*projectRuntime) error { return nil }

	// Connect-RPC GetProcesses must hit each project's own process-compose port.
	agentSvc := NewAgentServiceServer(s)
	for _, tc := range []struct{ id, wantSvc string }{
		{projA.ID, "svc-a"},
		{projB.ID, "svc-b"},
	} {
		req := connect.NewRequest(&gopb.GetProcessesRequest{})
		req.Header().Set(projectHeader, tc.id)
		resp, err := agentSvc.GetProcesses(context.Background(), req)
		if err != nil {
			t.Fatalf("GetProcesses(%s): %v", tc.id, err)
		}
		if !resp.Msg.GetAvailable() || len(resp.Msg.GetProcesses()) != 1 || resp.Msg.GetProcesses()[0].GetName() != tc.wantSvc {
			t.Fatalf("GetProcesses(%s): got %+v, want %q", tc.id, resp.Msg, tc.wantSvc)
		}
	}

	// REST /api/process-compose/processes must also hit each project's own port.
	pcHandler := s.requireProject((*Server).handleProcessComposeProcesses)
	for _, tc := range []struct{ id, wantSvc string }{
		{projA.ID, "svc-a"},
		{projB.ID, "svc-b"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/process-compose/processes", nil)
		req.Header.Set(projectHeader, tc.id)
		pcHandler(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.wantSvc) {
			t.Fatalf("REST processes(%s): code=%d body=%s, want %q", tc.id, rec.Code, rec.Body.String(), tc.wantSvc)
		}
	}

	// Legacy config and healthcheck caches must not bleed across projects.
	InvalidateConfigCache()
	scopedA := s.forRoot(repoA)
	scopedB := s.forRoot(repoB)
	scopedA.cacheConfig(map[string]any{"name": "alpha"})
	scopedB.cacheConfig(map[string]any{"name": "beta"})
	globalConfigCache.mu.RLock()
	gotA := globalConfigCache.entries[filepath.Clean(repoA)].config["name"]
	gotB := globalConfigCache.entries[filepath.Clean(repoB)].config["name"]
	globalConfigCache.mu.RUnlock()
	if gotA != "alpha" || gotB != "beta" {
		t.Fatalf("config cache bled across projects: A=%v B=%v", gotA, gotB)
	}

	scopedA.cacheResult(&HealthcheckResult{CheckID: "db", Status: HealthStatusHealthy})
	scopedB.cacheResult(&HealthcheckResult{CheckID: "db", Status: HealthStatusUnhealthy})
	if resA := scopedA.getCachedResult("db"); resA == nil || resA.Status != HealthStatusHealthy {
		t.Fatalf("healthcheck cache A: got %+v, want healthy", resA)
	}
	if resB := scopedB.getCachedResult("db"); resB == nil || resB.Status != HealthStatusUnhealthy {
		t.Fatalf("healthcheck cache B: got %+v, want unhealthy", resB)
	}
}

func createMinimalStackpanelRepo(t *testing.T, parent, pattern string) string {
	t.Helper()
	repo, err := os.MkdirTemp(parent, pattern)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(repo) })
	if err := os.MkdirAll(filepath.Join(repo, ".stack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".stack", "config.nix"), []byte("{ enable = true; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

func mustURLPort(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Port()
}

func writeStackpanelProfileJSON(t *testing.T, repo, pcPort string) {
	t.Helper()
	profileDir := filepath.Join(repo, ".stack", "profile")
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := fmt.Sprintf(`{"processComposePort":%s}`, pcPort)
	if err := os.WriteFile(filepath.Join(profileDir, "stackpanel.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
