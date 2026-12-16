@AGENTS.md

## Patterns

### Core vs. Extractable Modules

| Test | Belongs in **Core** | Belongs in an **Extractable Module / Plugin (ADR-0009)** |
| --- | --- | --- |
| **Needs Go CLI, RPC, or Nix eval plumbing?** | Yes — defines the extension contract (`hooks`, `files.entries`, `doctor`, `appBuildProviders`, `lazyNamespaces`). | No — only consumes core extension points. |
| **Applies to every Stackpanel project?** | Yes — cross-cutting invariants (purity, `.stack/` layout, secrets, ports, `isGlobalEval`). | No — tied to one language, package manager, bundler, or cloud (`bun`/`bun2nix`, `go`/`gomod2nix`, `rust`, `alchemy`). |
| **Brings external flake inputs or upstream patches?** | Avoid — core `flake.lock` should not carry ecosystem pins. | Yes — plugin owns its own `flake.lock` and updates independently. |
| **Churn & failure blast radius** | Changes rarely; strictly versioned contracts. | Tracks fast-moving upstream tools (e.g., Bun lockfile format bumps). |

**Zero-Core-Coupling Rule** for a module incubating in `nix/stackpanel/modules/<name>/`:

1. Depend on Stackpanel only through public `options.stackpanel.*` and `lib.stackpanel`. Do not import `nix/stackpanel/core/` internals.
2. Do not hardcode module names or module-specific option keys in `serialize.nix`, `cli.nix`, `mkModule.nix`, or `apps/stackpanel-go`.
3. If a module needs a new core capability, promote a generic extension point into core instead of special-casing the module.

Use `stackpanel.hooks` for CLI commands. For serialization, a bare `lazyNamespaces` entry such as `"go"` skips only `stackpanel.go`, not `apps.<name>.go` or `languages.go`. Use `"**.<key>"` for an opaque key at any depth: `stackpanel.lazyNamespaces = [ "**.bunDeps" "**.fetchBunDeps" ];` See [ADR-0009](docs/adr/0009-modules-are-flake-inputs.md) for the decision and [Writing extensions](apps/docs/content/docs/extensions/writing-extensions.mdx) for the author guide.
