package cmd

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	svc "github.com/darkmatter/stackpanel/stackpanel-go/pkg/services"
)

func resetPortFlags() {
	resetRootFlags()
	for _, name := range []string{"repo", "service"} {
		if f := ports.Flags().Lookup(name); f != nil {
			_ = f.Value.Set("")
			f.Changed = false
		}
	}
}

func TestPortCommand(t *testing.T) {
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
			args:           []string{"port", "foo/bar"},
			cfg:            defaultCfg,
			wantPort:       svc.BasePort("foo/bar"),
			wantEvalCalled: false,
		},
		{
			name:           "darkmatter/stackpanel positional arg computes 5700 without eval",
			args:           []string{"port", "darkmatter/stackpanel"},
			cfg:            defaultCfg,
			wantPort:       5700,
			wantEvalCalled: false,
		},
		{
			name:           "owner/repo/service positional arg computes service port without eval",
			args:           []string{"port", "foo/bar/postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "two positional args compute service port without eval",
			args:           []string{"port", "foo/bar", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "owner/repo positional arg with --service flag",
			args:           []string{"port", "foo/bar", "--service", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "--repo flag alone computes base port without eval",
			args:           []string{"port", "--repo", "foo/bar"},
			cfg:            defaultCfg,
			wantPort:       svc.BasePort("foo/bar"),
			wantEvalCalled: false,
		},
		{
			name:           "--repo and --service flags compute service port without eval",
			args:           []string{"port", "--repo", "foo/bar", "--service", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "--repo flag with positional service arg",
			args:           []string{"port", "--repo", "foo/bar", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("foo/bar", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "positional project name with --service flag",
			args:           []string{"port", "myapp", "--service", "postgres"},
			cfg:            defaultCfg,
			wantPort:       svc.StablePort("myapp", "postgres"),
			wantEvalCalled: false,
		},
		{
			name:           "no args computes current project base port",
			args:           []string{"port"},
			cfg:            defaultCfg,
			wantPort:       5700,
			wantEvalCalled: true,
		},
		{
			name:           "no args falls back to projectName when github is empty",
			args:           []string{"port"},
			cfg:            portsConfig{ProjectName: "myproject"},
			wantPort:       svc.BasePort("myproject"),
			wantEvalCalled: true,
		},
		{
			name:           "single service arg computes service port for current project",
			args:           []string{"port", "postgres"},
			cfg:            defaultCfg,
			wantPort:       5756,
			wantEvalCalled: true,
		},
		{
			name:           "--service flag computes service port for current project",
			args:           []string{"port", "--service", "postgres"},
			cfg:            defaultCfg,
			wantPort:       5756,
			wantEvalCalled: true,
		},
		{
			name:    "conflicting positional repo and --repo flag",
			args:    []string{"port", "foo/bar", "--repo", "baz/qux"},
			cfg:     defaultCfg,
			wantErr: "repo specified both",
		},
		{
			name:    "conflicting positional owner/repo/service and --service flag",
			args:    []string{"port", "foo/bar/web", "--service", "api"},
			cfg:     defaultCfg,
			wantErr: "service specified both",
		},
		{
			name:    "conflicting two positional args and --service flag",
			args:    []string{"port", "foo/bar", "web", "--service", "api"},
			cfg:     defaultCfg,
			wantErr: "service specified both",
		},
		{
			name:    "malformed leading slash",
			args:    []string{"port", "/bar"},
			cfg:     defaultCfg,
			wantErr: "invalid target",
		},
		{
			name:    "malformed trailing slash",
			args:    []string{"port", "foo/"},
			cfg:     defaultCfg,
			wantErr: "invalid target",
		},
		{
			name:    "malformed empty segment",
			args:    []string{"port", "foo//bar"},
			cfg:     defaultCfg,
			wantErr: "invalid target",
		},
		{
			name:    "too many slash segments",
			args:    []string{"port", "a/b/c/d"},
			cfg:     defaultCfg,
			wantErr: "invalid target",
		},
		{
			name:    "too many positional args",
			args:    []string{"port", "foo/bar", "web", "extra"},
			cfg:     defaultCfg,
			wantErr: "accepts at most 2 arg(s)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prevEval := evalPortsConfig
			t.Cleanup(func() {
				evalPortsConfig = prevEval
				resetPortFlags()
			})

			evalCalled := false
			evalPortsConfig = func(context.Context) (portsConfig, error) {
				evalCalled = true
				return tt.cfg, nil
			}

			resetPortFlags()
			buf := &bytes.Buffer{}
			rootCmd.SetOut(buf)
			rootCmd.SetErr(buf)
			rootCmd.SetArgs(tt.args)

			err := rootCmd.Execute()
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
