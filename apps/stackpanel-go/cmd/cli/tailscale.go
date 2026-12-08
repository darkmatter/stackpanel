package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// tailscaleRunFunc is overridable in tests.
var tailscaleRunFunc = func(ctx context.Context, args ...string) ([]byte, error) {
	path, err := exec.LookPath("tailscale")
	if err != nil {
		return nil, fmt.Errorf("tailscale CLI not found in PATH")
	}
	return exec.CommandContext(ctx, path, args...).CombinedOutput()
}

type tailscaleStatusJSON struct {
	BackendState string `json:"BackendState"`
	Self         struct {
		DNSName string `json:"DNSName"`
	} `json:"Self"`
}

func tailscaleDNSName(ctx context.Context) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := tailscaleRunFunc(runCtx, "status", "--json")
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("tailscale status failed: %s", msg)
		}
		return "", fmt.Errorf("tailscale status failed: %w", err)
	}
	var st tailscaleStatusJSON
	if err := json.Unmarshal(out, &st); err != nil {
		return "", fmt.Errorf("parse tailscale status: %w", err)
	}
	if st.BackendState != "Running" {
		return "", fmt.Errorf("tailscale is not running (state: %s); run 'tailscale up'", st.BackendState)
	}
	dnsName := strings.TrimSuffix(strings.TrimSpace(st.Self.DNSName), ".")
	if dnsName == "" {
		return "", fmt.Errorf("tailscale MagicDNS hostname is unavailable; enable MagicDNS in your tailnet")
	}
	return dnsName, nil
}

// tailscaleServeEnable exposes http://127.0.0.1:<port> over Tailscale HTTPS on
// the same port via `tailscale serve` and returns the resulting https://*.ts.net URL.
func tailscaleServeEnable(ctx context.Context, port int) (string, error) {
	dnsName, err := tailscaleDNSName(ctx)
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	target := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	httpsFlag := "--https=" + strconv.Itoa(port)
	out, err := tailscaleRunFunc(runCtx, "serve", "--bg", "--yes", httpsFlag, target)
	if err != nil && strings.Contains(string(out), "flag provided but not defined: -yes") {
		out, err = tailscaleRunFunc(runCtx, "serve", "--bg", httpsFlag, target)
	}
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("tailscale serve failed: %s", msg)
		}
		return "", fmt.Errorf("tailscale serve failed: %w", err)
	}
	return "https://" + net.JoinHostPort(dnsName, strconv.Itoa(port)), nil
}

// tailscaleServeDisable turns off the Tailscale Serve HTTPS handler for port
// without resetting any unrelated serve rules.
func tailscaleServeDisable(ctx context.Context, port int) error {
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	httpsFlag := "--https=" + strconv.Itoa(port)
	out, err := tailscaleRunFunc(runCtx, "serve", httpsFlag, "off")
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("tailscale serve off failed: %s", msg)
		}
		return fmt.Errorf("tailscale serve off failed: %w", err)
	}
	return nil
}

type tailscaleServeConfigJSON struct {
	Web map[string]struct {
		Handlers map[string]struct {
			Proxy string `json:"Proxy"`
		} `json:"Handlers"`
	} `json:"Web"`
}

// tailscaleServeEndpoint returns the active https://<dnsName>:<port> URL if
// `tailscale serve` is already proxying the agent port, or "" otherwise.
func tailscaleServeEndpoint(ctx context.Context, port int) string {
	dnsName, err := tailscaleDNSName(ctx)
	if err != nil {
		return ""
	}
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := tailscaleRunFunc(runCtx, "serve", "status", "--json")
	if err != nil {
		return ""
	}
	var cfg tailscaleServeConfigJSON
	if err := json.Unmarshal(out, &cfg); err != nil {
		return ""
	}
	hostPort := net.JoinHostPort(dnsName, strconv.Itoa(port))
	web, ok := cfg.Web[hostPort]
	if !ok {
		return ""
	}
	want1 := "http://127.0.0.1:" + strconv.Itoa(port)
	want2 := "http://localhost:" + strconv.Itoa(port)
	for _, h := range web.Handlers {
		p := strings.TrimSuffix(h.Proxy, "/")
		if p == want1 || p == want2 {
			return "https://" + hostPort
		}
	}
	return ""
}
