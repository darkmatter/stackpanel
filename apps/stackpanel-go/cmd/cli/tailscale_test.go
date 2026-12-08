package cmd

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestTailscaleServeEnableDisableAndDetect(t *testing.T) {
	prev := tailscaleRunFunc
	defer func() { tailscaleRunFunc = prev }()

	var calls [][]string
	serving := false
	tailscaleRunFunc = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, slices.Clone(args))
		switch {
		case len(args) >= 2 && args[0] == "status" && args[1] == "--json":
			return []byte(`{"BackendState":"Running","Self":{"DNSName":"devbox.tail1234.ts.net."}}`), nil
		case len(args) >= 4 && args[0] == "serve" && args[1] == "--bg":
			serving = true
			return []byte("Available within your tailnet:\nhttps://devbox.tail1234.ts.net:9876\n"), nil
		case len(args) == 3 && args[0] == "serve" && args[2] == "off":
			serving = false
			return nil, nil
		case len(args) == 3 && args[0] == "serve" && args[1] == "status":
			if !serving {
				return []byte(`{}`), nil
			}
			return []byte(`{"Web":{"devbox.tail1234.ts.net:9876":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:9876"}}}}}`), nil
		default:
			return nil, errors.New("unexpected args: " + strings.Join(args, " "))
		}
	}

	ctx := context.Background()
	if got := tailscaleServeEndpoint(ctx, 9876); got != "" {
		t.Fatalf("expected no active serve endpoint initially, got %q", got)
	}

	endpoint, err := tailscaleServeEnable(ctx, 9876)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint != "https://devbox.tail1234.ts.net:9876" {
		t.Fatalf("endpoint = %q, want https://devbox.tail1234.ts.net:9876", endpoint)
	}

	if got := tailscaleServeEndpoint(ctx, 9876); got != endpoint {
		t.Fatalf("detected serve endpoint = %q, want %q", got, endpoint)
	}

	if err := tailscaleServeDisable(ctx, 9876); err != nil {
		t.Fatal(err)
	}
	if got := tailscaleServeEndpoint(ctx, 9876); got != "" {
		t.Fatalf("expected serve endpoint cleared after disable, got %q", got)
	}
}

func TestTailscaleServeFallsBackWithoutYesFlag(t *testing.T) {
	prev := tailscaleRunFunc
	defer func() { tailscaleRunFunc = prev }()

	var retried bool
	tailscaleRunFunc = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "status" {
			return []byte(`{"BackendState":"Running","Self":{"DNSName":"box.ts.net."}}`), nil
		}
		if slices.Contains(args, "--yes") {
			return []byte("flag provided but not defined: -yes"), errors.New("exit 2")
		}
		retried = true
		return nil, nil
	}

	endpoint, err := tailscaleServeEnable(context.Background(), 9876)
	if err != nil {
		t.Fatal(err)
	}
	if !retried || endpoint != "https://box.ts.net:9876" {
		t.Fatalf("expected fallback without --yes, got retried=%v endpoint=%q", retried, endpoint)
	}
}
