# Gradient Binary Cache & CI

Stackpanel supports [wavelens/gradient](https://github.com/wavelens/gradient) as a Nix binary-cache provider in `stackpanel.binary-cache.gradient` and in Stackpanel Studio.

Stackpanel intentionally does **not** add `wavelens/gradient` as a core flake input:

- **License boundary:** Stackpanel is MIT-licensed; Gradient is AGPL-3.0-only. Keeping Gradient external avoids mixing licenses or forcing consumer lockfiles to pull Gradient's `nixos-unstable` and patched Nix overlay.
- **Native Nix CI config:** Gradient's CI features (`passthru.gradient`, `services.gradient.state.tasks`, and `system.gradient-deploy`) are already native Nix expressions, so projects configure them directly rather than through a duplicate wrapper schema.

## Binary Cache Configuration

Configure Gradient alongside (or instead of) Cachix in `.stack/config.nix` (Stackpanel wraps `.stack/config.nix` under `stackpanel` automatically):

```nix
{
  binary-cache = {
    enable = true;

    gradient = {
      enable = true;
      server = "https://gradient.darkmatter.io";
      cache = "main";
      public-key = "gradient.darkmatter.io-main:<public-key>";
    };
  };
}
```

The same settings can be edited in **Stackpanel Studio → Configuration → Binary Cache**.

### What the devshell configures

When `stackpanel.binary-cache.enable` and `stackpanel.binary-cache.gradient.enable` are enabled:

- Appends `extra-substituters = <server>/cache/<cache>` and `extra-trusted-public-keys = <public-key>` to `NIX_CONFIG`, preserving any existing `NIX_CONFIG` entries.
- Exports `GRADIENT_SERVER`, `GRADIENT_CACHE`, `GRADIENT_CACHE_URL`, and `GRADIENT_PUBLIC_KEY` for local scripts and CLI usage.

### Generated `@gen/config` metadata

When `stackpanel.codegen.config.enable` is enabled, Stackpanel emits non-secret Gradient metadata (`enable`, `server`, `cache`, `cacheUrl`, `publicKey`) into `@gen/config` under `PROJECT_CONFIG.binaryCache.gradient`. Check `PROJECT_CONFIG.binaryCache.gradient.enable` (and your cache enablement) before assuming the devshell hook is active.

### Trusted users and private caches (`/etc/nix/netrc`)

- **Trusted Nix users:** Nix only honors `extra-substituters` and `extra-trusted-public-keys` from `NIX_CONFIG` when the current user is listed in `nix.settings.trusted-users` (otherwise Nix logs an untrusted-substituter warning and skips the cache). For multi-user hosts, configure the substituter and public key at the system level in `nix.settings`.
- **Private caches:** Stackpanel intentionally does **not** set `netrc-file` in `NIX_CONFIG`. Nix's `netrc-file` is a restricted, scalar daemon setting whose default path is already `/etc/nix/netrc` — overriding it from a project's `NIX_CONFIG` is ignored for non-trusted users, rejects empty or relative/`~` paths, and clobbers credentials for other private caches.

Instead, configure `/etc/nix/netrc` at the host level (via `gradient-cli cache install-netrc`, or declaratively on NixOS with `sops-nix`):

```nix
sops.secrets.gradient-api-key = { };
sops.templates."nix-netrc" = {
  content = ''
    machine gradient.example.com
    login gradient
    password ${config.sops.placeholder.gradient-api-key}
  '';
  path = "/etc/nix/netrc"; # Nix's default netrc-file path
};
```

If a machine accesses multiple private caches (for example, both Gradient and a private Cachix cache), place all `machine ...` entries in the same `/etc/nix/netrc` file. See [Gradient: Share a Cache](https://wavelens.github.io/gradient/guides/share-a-cache/) for full details.

## Native Gradient CI, Exec Jobs, and Pull Deployment

Because Gradient evaluates standard Nix flakes directly, wire Gradient CI features in your repository's `flake.nix` and Gradient server/host modules without a Stackpanel wrapper.

### Gradient Exec apps (`passthru.gradient`)

`stackpanel.lib.mkFlake` uses `flake-parts`, whose typed `perSystem.apps` option only accepts `type`, `program`, and `meta` (it rejects `passthru`). Attach Exec apps by merging them onto the returned flake's `apps.<system>` attrset, keeping `sops` entries as Nix path literals (Gradient's evaluator rejects stringified paths):

```nix
let
  pkgs = inputs.nixpkgs.legacyPackages.x86_64-linux;
  base = stackpanel.lib.mkFlake {
    inherit inputs;
    src = ./.;
  };
in
base
// {
  apps = base.apps // {
    x86_64-linux = (base.apps.x86_64-linux or { }) // {
      release = {
        type = "app";
        program = "${pkgs.writeShellScript "release" ''
          echo "Running release check"
        ''}";
        passthru.gradient = {
          network = true;
          cpus = 2;
          memoryMb = 2048;
          secrets = [ "deploy-token" ];
          sops = [ ./.stack/secrets/vars/prod.sops.yaml ];
          dependsOn = null; # wait for manual click in Gradient UI
        };
      };
    };
  };
}
```

### Declarative Gradient server task (`services.gradient.state.tasks`)

On your Gradient server host, declare the task using a Nix list for `wildcard` (required since Gradient v2.1.1) and include `apps.<system>.*` whenever the task runs Exec jobs:

```nix
services.gradient.state.tasks.my-app = {
  project = "darkmatter";
  created_by = "admin";
  repository = "https://github.com/darkmatter/my-app";
  exec_enabled = true;
  wildcard = [
    "checks.x86_64-linux.*"
    "packages.x86_64-linux.*"
    "apps.x86_64-linux.*"
  ];
};
```

### Pull Deployment on NixOS hosts

Import upstream `gradient.nixosModules.client` on target NixOS hosts to pull and activate built `nixosConfigurations` automatically:

```nix
{
  imports = [ inputs.gradient.nixosModules.client ];

  system.gradient-deploy = {
    enable = true;
    server = "https://gradient.darkmatter.io";
    task = "darkmatter/my-app";
    apiKeyFile = "/run/secrets/gradient-deploy-key";
    dates = "04:00";
  };
}
```

> **MicroVM note:** Gradient's `type = [ "microvm" ]` Pull Deployment only manages **imperative** `microvm.nix` guests under `/var/lib/microvms`. Stackpanel's declarative `microvm.vms` hosts continue deploying via host-level `toplevel` switches or Colmena.
