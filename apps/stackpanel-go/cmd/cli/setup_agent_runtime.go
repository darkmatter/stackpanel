package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/config"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/service"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/reconcile"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/setupsession"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/tui"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/nixeval"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/services"
	"github.com/darkmatter/stackpanel/stackpanel-go/pkg/userconfig"
)

func runSetupRuntime(
	ctx context.Context,
	root, executable string,
	selected []string,
	opts setupFlags,
	ui *tui.SetupUI,
	debug io.Writer,
	state *setupManifest,
) (string, string, error) {
	base := opts.studioURL
	if base == "" {
		base = setupsession.DefaultStudioURL
	}
	if _, err := setupsession.StudioURL(base, setupsession.Session{}); err != nil {
		return "", "", err
	}
	studio, _ := url.Parse(base)
	origin := studio.Scheme + "://" + studio.Host
	ui.Stage(tui.SetupConnect, "Connecting your repository to Studio…")
	mgr, err := userconfig.NewManager()
	if err != nil {
		return "", "", err
	}
	project, err := mgr.AddProject(root, filepath.Base(root))
	if err != nil {
		return "", "", err
	}
	port := opts.agentPort
	if port == 0 {
		port = config.DefaultConfig().Port
	}
	localEndpoint := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))

	// Step 1: Ask whether to install the single global agent service (if not already installed).
	installService := false
	if port == config.DefaultConfig().Port {
		if svcMgr, svcErr := service.NewManager(); svcErr == nil {
			if st, stErr := svcMgr.Status(); stErr == nil && st.Installed {
				installService = true
			} else {
				ans, askErr := ui.Ask(
					fmt.Sprintf("Install the global Stackpanel agent service (%s) so all repos stay connected?", svcMgr.Backend()),
					"single",
					[]string{"Yes", "No"},
					[]string{"Yes"},
					true,
				)
				if askErr != nil {
					return "", "", askErr
				}
				installService = len(ans) > 0 && ans[0] == "Yes"
			}
		}
	}

	ui.Progress("Starting Stackpanel agent…")
	startCtx, cancelStart := context.WithTimeoutCause(
		ctx,
		45*time.Second,
		fmt.Errorf("global agent did not start; inspect %s or run 'stack agent service logs'", setupAgentLogPath()),
	)
	health, daemonStatus, err := ensureGlobalAgentService(startCtx, root, executable, localEndpoint, origin, port, installService, ui)
	cancelStart()
	if err != nil {
		return "", "", err
	}
	ui.Verified("Global agent · " + daemonStatus)
	ui.Progress("Starting selected development services…")
	if err := startSetupServices(ctx, root, executable, selected, debug); err != nil {
		return "", "", err
	}

	// Step 2: Ask whether to expose the agent over Tailscale Serve for remote access.
	activeEndpoint := localEndpoint
	tsEnabled := false
	existingTS := tailscaleServeEndpoint(ctx, port)
	if !opts.noBrowser {
		tsDefault := "No"
		if existingTS != "" {
			tsDefault = "Yes"
		}
		ans, askErr := ui.Ask(
			"Expose the agent over Tailscale Serve for remote access?",
			"single",
			[]string{"Yes", "No"},
			[]string{tsDefault},
			true,
		)
		if askErr != nil {
			return "", "", askErr
		}
		wantTS := len(ans) > 0 && ans[0] == "Yes"
		if wantTS {
			if existingTS != "" {
				activeEndpoint = existingTS
				tsEnabled = true
			} else {
				ui.Progress("Enabling Tailscale Serve…")
				tsURL, tsErr := tailscaleServeEnable(ctx, port)
				if tsErr != nil {
					ui.Warning("Tailscale Serve failed: " + tsErr.Error() + " (press t on the next step to retry)")
				} else {
					activeEndpoint = tsURL
					tsEnabled = true
				}
			}
		} else if existingTS != "" {
			ui.Progress("Disabling Tailscale Serve…")
			if tsErr := tailscaleServeDisable(ctx, port); tsErr != nil {
				ui.Warning("Could not disable Tailscale Serve: " + tsErr.Error())
			}
		}
	} else if existingTS != "" {
		activeEndpoint = existingTS
		tsEnabled = true
	}

	session, err := resumeSetupStudioSession(
		state,
		setupsession.Session{
			Root:           root,
			ProjectID:      project.ID,
			AgentID:        health.AgentID,
			Endpoint:       activeEndpoint,
			LocalEndpoint:  localEndpoint,
			Origin:         origin,
			RequireBrowser: !opts.noBrowser,
			Services:       selected,
		},
	)
	if err != nil {
		return "", "", err
	}

	// Step 3: Show the Studio URL (with `c` to copy and `t` to toggle Tailscale).
	if !opts.noBrowser {
		var mu sync.Mutex
		currentEndpoint := activeEndpoint
		currentTSEnabled := tsEnabled
		var browserErrMsg string

		publishConnect := func(tsBusy bool, tsErr string) (string, error) {
			link, err := setupsession.StudioURL(base, setupsession.Session{
				ID:        session.ID,
				ProjectID: session.ProjectID,
				Endpoint:  currentEndpoint,
			})
			if err != nil {
				return "", err
			}
			tsURL := ""
			if currentTSEnabled {
				tsURL = currentEndpoint
			}
			ui.SetConnectState(tui.SetupConnectState{
				URL:              link,
				TailscaleEnabled: currentTSEnabled,
				TailscaleBusy:    tsBusy,
				TailscaleURL:     tsURL,
				TailscaleError:   tsErr,
				BrowserError:     browserErrMsg,
			})
			return link, nil
		}

		ui.SetTailscaleToggle(func(enable bool) {
			var nextEndpoint string
			var toggleErr error
			if enable {
				nextEndpoint, toggleErr = tailscaleServeEnable(ctx, port)
			} else {
				toggleErr = tailscaleServeDisable(ctx, port)
				nextEndpoint = localEndpoint
			}
			mu.Lock()
			defer mu.Unlock()
			if toggleErr != nil {
				_, _ = publishConnect(false, toggleErr.Error())
				return
			}
			if err := setupsession.Update(session.ID, func(s *setupsession.Session) error {
				s.Endpoint = nextEndpoint
				s.LocalEndpoint = localEndpoint
				return nil
			}); err != nil {
				_, _ = publishConnect(false, err.Error())
				return
			}
			currentEndpoint = nextEndpoint
			currentTSEnabled = enable
			_, _ = publishConnect(false, "")
		})

		ui.Progress("Open Studio and pair with your agent")
		link, err := publishConnect(false, "")
		if err != nil {
			return "", "", err
		}
		if err := openSetupStudio(ctx, link); err != nil {
			mu.Lock()
			browserErrMsg = "Could not launch a browser automatically. Copy or open the Studio URL above."
			_, _ = publishConnect(false, "")
			mu.Unlock()
		}
		if err := waitForSetupStudio(ctx, session.ID); err != nil {
			return "", "", fmt.Errorf(
				"%w; open Studio, pair, and retry setup (agent log: %s)",
				err,
				setupAgentLogPath(),
			)
		}
		mu.Lock()
		activeEndpoint = currentEndpoint
		mu.Unlock()
	}
	ui.Progress("Verifying runtime with stack doctor…")
	report, err := runFreshDoctorArgs(ctx, root, executable, debug,
		[]string{"--strict", "--scope", "runtime", "--setup-session", session.ID, "--json"},
		[]string{"checks", "runtime", "verification"})
	if err != nil {
		if report != nil {
			var rendered bytes.Buffer
			report.Render(
				&rendered,
				reconcile.RenderOptions{
					Title:   "stack doctor · runtime verification",
					Verbose: true,
				},
			)
			return "", "", fmt.Errorf("%w\n%s", err, rendered.String())
		}
		return "", "", err
	}
	ui.Verified("Local services · runtime doctor passed")
	if opts.noBrowser {
		return "Repository and runtime verified. Studio unverified (--no-browser).", "", nil
	}
	// Keep custom endpoints in the bookmark, without the expiring receipt.
	session.ID = ""
	session.Endpoint = activeEndpoint
	link, err := setupsession.StudioURL(base, session)
	if err != nil {
		return "", "", err
	}
	ui.Verified("Studio · browser connection confirmed")
	return "Repository, global agent, and Studio verified.", link, nil
}

// Reuse a live browser handoff after interruption, but never stale readiness
// evidence or a receipt bound to a different agent, origin, or runtime scope.
func resumeSetupStudioSession(
	state *setupManifest,
	want setupsession.Session,
) (setupsession.Session, error) {
	if state.StudioSession != "" {
		if old, err := setupsession.Load(
			state.StudioSession,
		); err == nil && old.Root == want.Root &&
			old.ProjectID == want.ProjectID && old.AgentID == want.AgentID &&
			(old.Endpoint == want.Endpoint || (old.LocalEndpoint != "" && old.LocalEndpoint == want.LocalEndpoint)) &&
			old.Origin == want.Origin && old.RequireBrowser == want.RequireBrowser &&
			slices.Equal(old.Services, want.Services) {
			if old.Endpoint != want.Endpoint || old.LocalEndpoint != want.LocalEndpoint {
				_ = setupsession.Update(old.ID, func(s *setupsession.Session) error {
					s.Endpoint = want.Endpoint
					s.LocalEndpoint = want.LocalEndpoint
					return nil
				})
				old.Endpoint = want.Endpoint
				old.LocalEndpoint = want.LocalEndpoint
			}
			return old, nil
		}
	}
	session, err := setupsession.Create(want)
	if err != nil {
		return session, err
	}
	state.StudioSession = session.ID
	return session, state.save()
}

// ensureGlobalAgentService starts or reuses the single per-user Stackpanel
// agent daemon that serves all registered repositories. When installService is
// true on the default port, it installs and starts the OS login service
// (launchd on macOS, systemd --user on Linux), falling back to a detached
// global background daemon when no OS service manager is available.
func ensureGlobalAgentService(
	ctx context.Context,
	root, executable, endpoint, origin string,
	port int,
	installService bool,
	ui *tui.SetupUI,
) (setupsession.Health, string, error) {
	client := &http.Client{Timeout: time.Second}
	validate := func(health setupsession.Health) error {
		if health.SetupVersion < 1 {
			return fmt.Errorf(
				"running agent needs updating; restart it with %s agent service restart",
				executable,
			)
		}
		if !health.MultiProject && filepath.Clean(health.ProjectRoot) != filepath.Clean(root) {
			return fmt.Errorf(
				"running single-project agent serves %s; stop it and run 'stack agent service install' for multi-repo support (or pass --agent-port)",
				health.ProjectRoot,
			)
		}
		return nil
	}

	svcMgr, svcErr := service.NewManager()
	defaultPort := port == config.DefaultConfig().Port

	// 1. Check if an agent is already responding on endpoint.
	existingHealth, healthErr := setupsession.ReadHealth(client, endpoint)
	if healthErr == nil {
		// If the OS service is already installed and the agent on endpoint is
		// healthy and passes validation (multi-project), reuse it directly without
		// trying to stop or reinstall it — /health already proves it is running.
		svcInstalled := false
		svcBackend := ""
		if defaultPort && svcErr == nil {
			if st, stErr := svcMgr.Status(); stErr == nil {
				svcInstalled = st.Installed
				svcBackend = st.Backend
			}
		}
		if (!installService || !defaultPort || svcErr != nil || svcInstalled) && validate(existingHealth) == nil {
			if svcInstalled {
				return existingHealth, fmt.Sprintf("%s · running for all repos", svcBackend), nil
			}
			if defaultPort && svcErr == nil {
				return existingHealth, "running for all repos (run 'stack agent service install' for login auto-start)", nil
			}
			return existingHealth, fmt.Sprintf("running on %s (all repos)", endpoint), nil
		}
		// If the user asked to install the global service on the default port and
		// the running agent is unmanaged or outdated, stop it cleanly first.
		if installService && defaultPort && svcErr == nil {
			if ui != nil {
				ui.Progress("Replacing existing Stackpanel agent with global service…")
			}
			if svcInstalled {
				_ = svcMgr.Stop()
			}
			if err := stopUnmanagedAgentOnPort(ctx, port, endpoint); err != nil {
				return existingHealth, "", fmt.Errorf("could not stop existing agent on %s before installing service: %w", endpoint, err)
			}
		} else if err := validate(existingHealth); err != nil {
			return existingHealth, "", err
		}
	}

	// Never start a second process over a port occupied by a non-Stackpanel process.
	u, _ := url.Parse(endpoint)
	if conn, err := net.DialTimeout("tcp", u.Host, time.Second); err == nil {
		conn.Close()
		return setupsession.Health{}, "", fmt.Errorf(
			"%s is occupied but is not a healthy Stackpanel agent",
			endpoint,
		)
	}

	// 2. When requested on the default port, install & start the OS login service.
	if installService && defaultPort && svcErr == nil {
		execPath := preferredServiceExecutable(executable)
		installErr := svcMgr.Install(service.InstallOptions{
			ExecPath: execPath,
			Port:     port,
			Force:    true,
		})
		if installErr == nil {
			health, err := waitForAgentHealth(ctx, client, endpoint, nil, validate)
			if err == nil {
				return health, fmt.Sprintf("%s · installed and running for all repos", svcMgr.Backend()), nil
			}
			return setupsession.Health{}, "", fmt.Errorf("global agent service installed (%s) but did not become healthy: %w", svcMgr.Backend(), err)
		}
		if ui != nil {
			ui.Warning("Could not install login service (" + firstLine(installErr.Error()) + "); starting background global agent instead.")
		}
	}

	// 3. Fallback (or user chose No to login service): start a detached global agent from $HOME.
	health, err := startDetachedGlobalAgent(ctx, executable, endpoint, origin, port, client, validate)
	if err != nil {
		return setupsession.Health{}, "", err
	}
	return health, fmt.Sprintf("background daemon on %s (all repos)", endpoint), nil
}

// preferredServiceExecutable uses the stable PATH symlink (e.g.
// ~/.nix-profile/bin/stack) only when it resolves to the same binary that is
// currently running. Otherwise (such as running a freshly built ./stack while
// an older binary is in ~/.nix-profile), it keeps the current executable so the
// installed service matches the running version.
func preferredServiceExecutable(currentExec string) string {
	resolved, err := service.ResolveExecutable("")
	if err != nil || resolved.Path == "" {
		return currentExec
	}
	if currentExec == "" {
		return resolved.Path
	}
	curReal, err1 := filepath.EvalSymlinks(currentExec)
	resReal, err2 := filepath.EvalSymlinks(resolved.Path)
	if err1 == nil && err2 == nil && curReal == resReal {
		return resolved.Path
	}
	return currentExec
}

var ssPIDPattern = regexp.MustCompile(`"([^"]+)",pid=(\d+)`)

// stopUnmanagedAgentOnPort gracefully stops a confirmed Stackpanel agent
// listening on port so the global OS service can bind that port cleanly.
func stopUnmanagedAgentOnPort(ctx context.Context, port int, endpoint string) error {
	// Double-check the listener is actually a Stackpanel agent before signalling anything.
	health, err := setupsession.ReadHealth(&http.Client{Timeout: time.Second}, endpoint)
	if err != nil {
		return nil
	}
	pid := health.PID
	if pid <= 0 || pid == os.Getpid() {
		pid = findListeningAgentPID(ctx, port)
	}
	if pid <= 0 || pid == os.Getpid() {
		return fmt.Errorf(
			"could not identify PID of running agent on port %d; stop it with %s and retry",
			port,
			manualStopAgentHint(port),
		)
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	u, _ := url.Parse(endpoint)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", u.Host, 150*time.Millisecond)
		if err != nil {
			return nil
		}
		conn.Close()
		time.Sleep(150 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for range 10 {
		conn, err := net.DialTimeout("tcp", u.Host, 150*time.Millisecond)
		if err != nil {
			return nil
		}
		conn.Close()
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf(
		"timed out waiting for existing agent (pid %d) to release port %d; run `kill %d` or `stack agent service stop` and retry",
		pid,
		port,
		pid,
	)
}

func manualStopAgentHint(port int) string {
	if runtime.GOOS == "darwin" {
		return fmt.Sprintf("`stack agent service stop` (or `kill $(/usr/sbin/lsof -t -iTCP:%d -sTCP:LISTEN)`)", port)
	}
	return fmt.Sprintf("`stack agent service stop` (or `ss -tlnp 'sport = :%d'` to find and kill its PID)", port)
}

func findListeningAgentPID(ctx context.Context, port int) int {
	if info, err := service.ReadRuntimeInfo(port); err == nil && info.PID > 0 && info.PID != os.Getpid() {
		if syscall.Kill(info.PID, 0) == nil {
			return info.PID
		}
	}
	// Inside a Nix devshell, XDG_STATE_HOME may differ from launchd/systemd's
	// default ~/.local/state; check the standard path as well.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		name := "runtime.json"
		if port != 0 && port != 9876 {
			name = fmt.Sprintf("runtime-%d.json", port)
		}
		fallbackPath := filepath.Join(home, ".local", "state", "stackpanel", "agent", name)
		if data, err := os.ReadFile(fallbackPath); err == nil {
			var info service.RuntimeInfo
			if jsonErr := json.Unmarshal(data, &info); jsonErr == nil && info.PID > 0 && info.PID != os.Getpid() {
				if syscall.Kill(info.PID, 0) == nil {
					return info.PID
				}
			}
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	// Linux: `ss -tlnp sport = :<port>`
	for _, candidate := range []string{"ss", "/usr/sbin/ss", "/sbin/ss"} {
		ssPath, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		if out, err := exec.CommandContext(runCtx, ssPath, "-tlnp", fmt.Sprintf("sport = :%d", port)).CombinedOutput(); err == nil {
			if pid := parseSSAgentPID(string(out)); pid > 0 {
				return pid
			}
		}
		break
	}
	// macOS / Linux fallback: check both PATH and /usr/sbin/lsof (clean Nix
	// devshells on macOS often omit /usr/sbin from PATH).
	for _, candidate := range []string{"lsof", "/usr/sbin/lsof", "/usr/bin/lsof"} {
		lsofPath, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		if out, err := exec.CommandContext(runCtx, lsofPath, "-nP", fmt.Sprintf("-iTCP:%d", port), "-sTCP:LISTEN", "-F", "pc").CombinedOutput(); err == nil {
			if pid := parseLsofAgentPID(string(out)); pid > 0 {
				return pid
			}
		}
		break
	}
	return 0
}

func parseSSAgentPID(out string) int {
	for _, m := range ssPIDPattern.FindAllStringSubmatch(out, -1) {
		name := strings.ToLower(m[1])
		if strings.Contains(name, "stack") {
			if pid, err := strconv.Atoi(m[2]); err == nil && pid > 0 {
				return pid
			}
		}
	}
	return 0
}

func parseLsofAgentPID(out string) int {
	var curPID int
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "p") {
			curPID, _ = strconv.Atoi(strings.TrimSpace(line[1:]))
		} else if strings.HasPrefix(line, "c") && curPID > 0 {
			name := strings.ToLower(strings.TrimSpace(line[1:]))
			if strings.Contains(name, "stack") {
				return curPID
			}
		}
	}
	return 0
}

func startDetachedGlobalAgent(
	ctx context.Context,
	executable, endpoint, origin string,
	port int,
	client *http.Client,
	validate func(setupsession.Health) error,
) (setupsession.Health, error) {
	path := setupAgentLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return setupsession.Health{}, err
	}
	logFile, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return setupsession.Health{}, err
	}
	defer logFile.Close()

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "/"
	}
	args := []string{
		"agent",
		"--port",
		strconv.Itoa(port),
	}
	if origin != "" {
		args = append(args, "--host", origin)
	}
	cmd := services.NewBackgroundProcess(executable, args...)
	cmd.Dir = home
	cmd.Env = freshSetupEnvironment(os.Environ())
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return setupsession.Health{}, err
	}
	process := &startedLocalAgent{pgid: cmd.Process.Pid, done: make(chan struct{})}
	go func() {
		process.err = cmd.Wait()
		close(process.done)
	}()
	ready := false
	defer func() {
		if !ready {
			process.stop()
		}
	}()
	health, err := waitForAgentHealth(ctx, client, endpoint, process, validate)
	if err != nil {
		return setupsession.Health{}, err
	}
	ready = true
	return health, nil
}

func waitForAgentHealth(
	ctx context.Context,
	client *http.Client,
	endpoint string,
	process *startedLocalAgent,
	validate func(setupsession.Health) error,
) (setupsession.Health, error) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var procDone <-chan struct{}
	if process != nil {
		procDone = process.done
	}
	for {
		if health, err := setupsession.ReadHealth(client, endpoint); err == nil {
			if err := validate(health); err != nil {
				return health, err
			}
			return health, nil
		}
		select {
		case <-ctx.Done():
			return setupsession.Health{}, context.Cause(ctx)
		case <-procDone:
			return setupsession.Health{}, fmt.Errorf(
				"global agent exited (%v); inspect %s",
				process.err,
				setupAgentLogPath(),
			)
		case <-ticker.C:
		}
	}
}

func setupAgentLogPath() string {
	return filepath.Join(filepath.Dir(userconfig.GetConfigPath()), "agent.log")
}

// Only created after starting our own session leader; never derive a PID or
// process group from a reused agent's health endpoint or listening port.
type startedLocalAgent struct {
	pgid int
	done chan struct{}
	err  error // written by the sole waiter before closing done
}

func (p *startedLocalAgent) stop() {
	if err := syscall.Kill(-p.pgid, syscall.SIGTERM); err == nil {
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
		}
		// A wrapper can exit before its descendants, or ignore SIGTERM.
		_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
	}
	<-p.done // reap nix develop before allowing the foreground CLI to exit
}

func ensureLocalAgent(
	ctx context.Context,
	root, executable, endpoint, origin string,
	port int,
) (setupsession.Health, *startedLocalAgent, error) {
	client := &http.Client{Timeout: time.Second}
	validate := func(health setupsession.Health) error {
		if filepath.Clean(health.ProjectRoot) != filepath.Clean(root) {
			return fmt.Errorf(
				"running agent serves %s; use --agent-port for a separate agent or restart it for %s",
				health.ProjectRoot,
				root,
			)
		}
		if !health.DevshellReady {
			return fmt.Errorf(
				"running agent has no devshell environment; restart it from this repository devshell",
			)
		}
		if health.SetupVersion < 1 {
			return fmt.Errorf(
				"running agent needs updating; restart it with %s agent --project-root %s",
				executable,
				root,
			)
		}
		return nil
	}
	if health, err := setupsession.ReadHealth(client, endpoint); err == nil {
		return health, nil, validate(health)
	}
	// Never start a second process over an occupied endpoint.
	u, _ := url.Parse(endpoint)
	if conn, err := net.DialTimeout("tcp", u.Host, time.Second); err == nil {
		conn.Close()
		return setupsession.Health{}, nil, fmt.Errorf(
			"%s is occupied but is not a healthy Stackpanel agent",
			endpoint,
		)
	}
	path := setupAgentLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return setupsession.Health{}, nil, err
	}
	log, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return setupsession.Health{}, nil, err
	}
	defer log.Close()
	flags, err := nixeval.SetupFlakeArgs(root)
	if err != nil {
		return setupsession.Health{}, nil, err
	}
	args := append([]string{"develop", "."}, flags...)
	args = append(
		args,
		"--command",
		executable,
		"agent",
		"--project-root",
		root,
		"--port",
		strconv.Itoa(port),
		"--host",
		origin,
	)
	cmd := services.NewBackgroundProcess("nix", args...)
	cmd.Dir = root
	cmd.Env = freshSetupEnvironment(os.Environ())
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return setupsession.Health{}, nil, err
	}
	process := &startedLocalAgent{pgid: cmd.Process.Pid, done: make(chan struct{})}
	go func() {
		process.err = cmd.Wait()
		close(process.done)
	}()
	ready := false
	defer func() {
		if !ready {
			process.stop()
		}
	}()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return setupsession.Health{}, nil, context.Cause(ctx)
		case <-process.done:
			return setupsession.Health{}, nil, fmt.Errorf(
				"local agent exited (%v); inspect %s",
				process.err,
				path,
			)
		case <-ticker.C:
			if health, err := setupsession.ReadHealth(client, endpoint); err == nil {
				if err := validate(health); err != nil {
					return health, nil, err
				}
				ready = true
				return health, process, nil
			}
		}
	}
}

func startSetupServices(
	ctx context.Context,
	root, executable string,
	selected []string,
	out io.Writer,
) error {
	for _, name := range selected {
		if services.Get(name) == nil {
			return fmt.Errorf("unsupported local service %q", name)
		}
		if err := runSetupShell(
			ctx,
			root,
			out,
			executable,
			"services",
			"start",
			name,
			"--no-tui",
		); err != nil {
			return err
		}
	}
	return nil
}

func openSetupStudio(ctx context.Context, link string) error {
	launcher := "xdg-open"
	if runtime.GOOS == "darwin" {
		launcher = "open"
	}
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exec.CommandContext(runCtx, launcher, link).Run()
}

func waitForSetupStudio(ctx context.Context, id string) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		s, err := setupsession.Load(id)
		if err != nil {
			return err
		}
		if !s.ReadyAt.IsZero() && s.Connection != "" &&
			time.Since(s.ConnectedAt) < 15*time.Second {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
