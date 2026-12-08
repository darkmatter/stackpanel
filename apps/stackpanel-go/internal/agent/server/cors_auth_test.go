package server

import (
	"testing"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/agent/config"
)

func TestIsOriginAllowed(t *testing.T) {
	tests := []struct {
		name           string
		origin         string
		allowedOrigins []string
		want           bool
	}{
		// Loopback
		{name: "http localhost", origin: "http://localhost:3000", want: true},
		{name: "https 127.0.0.1", origin: "https://127.0.0.1", want: true},
		{name: "ipv6 loopback", origin: "http://[::1]:8080", want: true},
		{name: "caddy myapp.localhost", origin: "https://myapp.localhost", want: true},

		// Tailscale
		{name: "tailscale", origin: "https://laptop.tail-scale.ts.net", want: true},

		// Hosted UI (stackpanel.com only — no invented subdomains)
		{name: "stackpanel.com", origin: "https://stackpanel.com", want: true},
		{name: "http stackpanel.com rejected", origin: "http://stackpanel.com", want: false},
		{name: "local.stackpanel.com rejected", origin: "https://local.stackpanel.com", want: false},
		{name: "local.stackpanel.dev rejected", origin: "https://local.stackpanel.dev", want: false},
		{name: "stackpanel.dev rejected", origin: "https://stackpanel.dev", want: false},
		{
			name:   "subdomain spoof rejected",
			origin: "https://stackpanel.com.evil.example",
			want:   false,
		},

		// Random untrusted origins
		{name: "evil.example", origin: "https://evil.example", want: false},
		{name: "stackpanel.com sub", origin: "https://app.stackpanel.com", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{config: &config.Config{AllowedOrigins: tc.allowedOrigins}}
			if got := s.isOriginAllowed(tc.origin); got != tc.want {
				t.Errorf("isOriginAllowed(%q) = %v, want %v", tc.origin, got, tc.want)
			}
		})
	}
}

// TestIsOriginAllowed_StackpanelBypassesAllowlist verifies that configuring
// AllowedOrigins for some other tooling does NOT disable https://stackpanel.com.
func TestIsOriginAllowed_StackpanelBypassesAllowlist(t *testing.T) {
	s := &Server{config: &config.Config{
		AllowedOrigins: []string{"https://internal-tool.example"},
	}}

	if !s.isOriginAllowed("https://stackpanel.com") {
		t.Errorf("expected https://stackpanel.com to remain allowed when AllowedOrigins is set")
	}
	if !s.isOriginAllowed("https://internal-tool.example") {
		t.Errorf("expected configured origin to be allowed")
	}
	if s.isOriginAllowed("https://local.stackpanel.com") {
		t.Errorf("expected https://local.stackpanel.com to be rejected")
	}
}
