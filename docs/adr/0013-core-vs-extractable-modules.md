# 0013 — Core vs. extractable modules

- **Status**: Accepted
- **Date**: 2026-12-15

## Context

ADR-0009 establishes how projects select and pin modules. It does not decide which features belong in core. A bundled integration is harder to move to its own flake if the CLI knows its name, the serializer knows its options, or core pins its tools.

## Decision

Use the same boundary for an in-tree module as for one distributed as a flake input:

| Test | Core | Extractable module / plugin |
| --- | --- | --- |
| Who needs CLI, RPC or Nix evaluation changes? | Core defines the public contract, such as command hooks or build providers. | A module consumes the contract to implement a particular integration. |
| Does it apply to every project? | Core enforces shared rules such as pure evaluation, port allocation and the `.stack/` layout. | A module serves projects that use its language, package manager, bundler or cloud provider. |
| Who owns upstream pins and patches? | Keep ecosystem-specific pins and patches out of core. | The module owns those inputs, its lock file and any compatibility patches. |
| Who must change when an upstream tool changes? | Shared contracts change infrequently and are versioned. | The integration can track changes such as Bun lockfile revisions without a core release. |

### Zero-core-coupling rule

A module incubating in `nix/stackpanel/modules/<name>/` must be extractable without a core patch:

1. Depend on Stackpanel only through public `options.stackpanel.*` and `lib.stackpanel`. Do not import `nix/stackpanel/core/` internals.
2. Keep module names and module-specific option keys out of `serialize.nix`, `cli.nix`, `mkModule.nix` and `apps/stackpanel-go`.
3. If a public capability is missing, add a generic extension point to core instead of a branch for the module.

For example, core runs `stackpanel.hooks` for mutating CLI commands (ADR-0012). The Bun module registers its install step for `stack update`; the command handler does not need to know about Bun.

Likewise, modules tell the serializer which values to skip through `stackpanel.lazyNamespaces`. A bare `"go"` skips only the root `stackpanel.go`, not `apps.<name>.go` or `languages.go`. A selector of the form `"**.<key>"` skips that key at any depth, before its value is forced. For example, `stackpanel.lazyNamespaces = [ "**.bunDeps" "**.fetchBunDeps" ];` keeps those values opaque without putting either key in core.

## Consequences

Moving an integration to its own flake changes how the consumer selects it, not how core runs it. Upstream breakage can be fixed and released by the module owner. A genuinely missing capability requires designing a public contract that core can continue to support.

## Alternatives considered

- **Special-case bundled integrations in core.** This is shorter for the first integration but gives it behavior that an external module cannot reproduce.
- **Require a separate flake from day one.** That separates release cycles but makes incubation harder and does not prevent a module from relying on private core APIs.

## References

- [ADR-0009 — Module distribution is flake-native](./0009-modules-are-flake-inputs.md)
- [ADR-0012 — Modules hook into mutating CLI commands](./0012-module-command-hooks.md)
- [Writing a module — canonical author-facing decision table](../../apps/docs/content/docs/extensions/writing-extensions.mdx#core-vs-extractable-module)
