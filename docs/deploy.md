# Deployment

## Web and docs previews

The `Deploy` workflow deploys the root `alchemy.run.ts` stack with the `pr-<number>` stage. Every stage, local `dev` included, stores its resource IDs in the account's shared Cloudflare state store (`Cloudflare.state()`), so closing a PR can destroy the right resources.

The `alchemy-state-store` Worker is shared with other darkmatter repositories. When a deploy's Alchemy release speaks a newer state-store protocol than the store runs, Alchemy upgrades the store in place, and that is the intended path: keep every repository on the latest Alchemy release. When the store already runs a newer protocol than this workspace's Alchemy, Alchemy leaves the store untouched and the deploy stops before changing anything. To fix that, upgrade the workspace's `alchemy` and `@alchemy.run/*` packages together, with the Effect and Distilled versions that release requires. Do not reset the store or rotate its keys to repair a preview.

## Building Containers

Build OCI-compatible container images for your apps:

```bash
# Build a container for a specific app
nix build --impure ".#packages.x86_64-linux.container-<app-name>"

# Example: build container for an app named "api"
nix build --impure ".#packages.x86_64-linux.container-api"

# Load into Docker
docker load < result

# Or use the convenience script
container-build <app-name>
```

## Configuration

Define containers in your `flake.nix`:

```nix
stack.apps.api = {
  port = 1;
  root = "./apps/api";
  build = "bun run build";
  
  container = {
    enable = true;
    entrypoint = [ "${pkgs.bun}/bin/bun" "run" "dist/index.js" ];
  };
};
```

Or define them separately:

```nix
stack.containers.api = {
  enable = true;
  name = "myapp-api";
  tag = "latest";
  
  config = {
    entrypoint = [ "${pkgs.bun}/bin/bun" "run" "dist/index.js" ];
    env = {
      NODE_ENV = "production";
    };
  };
};
```

## Deployment Targets

Configure deployment for your apps:

```nix
stack.apps.api = {
  port = 1;
  root = "./apps/api";
  
  deployment = {
    enable = true;
    host = "fly";  # or "cloudflare", "vercel", "aws"
    
    fly = {
      appName = "myapp-api";
      region = "iad";
      memory = "512mb";
      cpus = 1;
    };
  };
};
```

See the full [deployment documentation](https://stack.dev/docs/deployment) for more details.