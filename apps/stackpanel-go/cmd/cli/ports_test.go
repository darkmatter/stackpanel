package cmd

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	svc "github.com/darkmatter/stackpanel/stackpanel-go/pkg/services"
)

func TestPortCommand(t *testing.T) {
	t.Parallel()

	defaultCfg := portsConfig{
		Github:      "darkmatter/stackpanel",
		ProjectName: "stackpanel",
		Name:        "stackpanel",
	}

	tests := []struct {
		name           string
		args           []string
		cfg            portsConfig
		wantPort       int
		wantEvalCalled bool
		wantErr        string
	}{
		{
			name:           "owner/repo positional arg computes base port without eval",
			args:           []string{"foo/bar"},
			cfg:            defaultCfg,
			wantPort:       svc.BasePort("foo/bar"),
			wantEvalCalled: false,
		},
		{
			name:           "darkmatter/stackpanel positional arg computes 5700 without eval",
			args:           []string{"darkmatter/stackpanel"},
			cfg:            defaultCfg,
			wantPort:       5700,
			wantEvalCalled: false,
		},
		{
			name:           "owner/repo/service positional arg computes service port without eval",
			args:           []string{"foo/bar/postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "two positional args compute service port without eval",
			args:           []string{"foo/bar", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "owner/repo positional arg with --service flag",
			args:           []string{"foo/bar", "--service", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "--repo flag alone computes base port without eval",
			args:           []string{"--repo", "foo/bar"},
			cfg:            defaultCfg,
			wantPort:       svc.BasePort("foo/bar"),
			wantEvalCalled: false,
		},
		{
			name:           "--repo and --service flags compute service port without eval",
			args:           []string{"--repo", "foo/bar", "--service", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "--repo flag with positional service arg",
			args:           []string{"--repo", "foo/bar", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "positional project name with --service flag",
			args:           []string{"myapp", "--service", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("myapp", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "no args computes current project base port",
			args:           []string{},
			cfg:            defaultCfg,
			wantPort:       5700,
			wantEvalCalled: true,
		},
		{
			name:           "no args falls back to projectName when github is empty",
			args:           []string{},
			cfg:            portsConfig{ProjectName: "myproject"},
			wantPort:       svc.BasePort("myproject"),
			wantEvalCalled: true,
		},
		{
			name:           "single service arg computes service port for current project",
			args:           []string{"postgres"},
			cfg:            defaultCfg,
			wantPort:       5756,
			wantEvalCalled: true,
		},
		{
			name:           "--service flag computes service port for current project",
			args:           []string{"--service", "postgres"},
			cfg:            defaultCfg,
			wantPort:       5756,
			wantEvalCalled: true,
		},
		{
			name:    "conflicting positional repo and --repo flag",
			args:    []string{"foo/bar", "--repo", "baz/qux"},
			cfg:     defaultCfg,
			wantErr: "repo specified both",
		},
		{
			name:    "conflicting positional owner/repo/service and --service flag",
			args:    []string{"foo/bar/web", "--service", "api"},
			cfg:     defaultCfg,
			wantErr: "service specified both",
		},
		{
			name:    "conflicting two positional args and --service flag",
			args:    []string{"foo/bar", "web", "--service", "api"},
			cfg:     defaultCfg,
			wantErr: "service specified both",
		},
		{
			name:    "malformed leading slash",
			args:    []string{"/bar"},
			cfg:     defaultCfg,
			wantErr: "invalid target",
		},
		{
			name:    "malformed trailing slash",
			args:    []string{"foo/"},
			cfg:     defaultCfg,
			wantErr: "invalid target",
		},
		{
			name:    "malformed empty segment",
			args:    []string{"foo//bar"},
			cfg:     defaultCfg,
			wantErr: "invalid target",
		},
		{
			name:    "too many slash segments",
			args:    []string{"a/b/c/d"},
			cfg:     defaultCfg,
			wantErr: "invalid target",
		},
		{
			name:    "too many positional args",
			args:    []string{"foo/bar", "web", "extra"},
			cfg:     defaultCfg,
			wantErr: "accepts at most 2 arg(s)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			evalCalled := false
			cmd := newPortCmdWithEval(func(context.Context) (portsConfig, error) {
				evalCalled = true
				return tt.cfg, nil
			})
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true

			buf := &bytes.Buffer{}
			cmd.SetOut(buf)
			cmd.SetErr(buf)
			cmd.SetArgs(tt.args)

			err := cmd.Execute()
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil (output: %q)", tt.wantErr, buf.String())
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %q, want to contain %q", err.Error(), tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v (output: %q)", err, buf.String())
			}

			if evalCalled != tt.wantEvalCalled {
				t.Errorf("evalPortsConfig called = %v, want %v", evalCalled, tt.wantEvalCalled)
			}

			wantOut := fmt.Sprintf("%d\n", tt.wantPort)
			if got := buf.String(); got != wantOut {
				t.Errorf("stdout = %q, want %q", got, wantOut)
			}
		})
	}
}

func TestPortCommandRegisteredOnRoot(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"port"})
	if err != nil {
		t.Fatalf("rootCmd.Find(port) failed: %v", err)
	}
	if cmd == nil || cmd.Name() != "port" {
		t.Fatalf("expected port subcommand on rootCmd, got %v", cmd)
	}
}
