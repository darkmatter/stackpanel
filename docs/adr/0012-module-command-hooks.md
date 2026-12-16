# 0012 — Modules hook into mutating CLI commands

- **Status**: Accepted
- **Date**: 2026-12-15

## Context

A module can initialize a devshell (`devshell.hooks`), report what it observes (`doctor`), contribute build pipeline steps (`tasks`), offer a command a person can invoke (`scripts`), declare generated files (`files.entries`), or expose a Studio RPC action (`modules.<id>.actions`). None of these tells the CLI to run something *because a particular project command is being applied*. For example, after `stack update` changes the project's inputs, the Bun module needs to install workspace dependencies with the selected Bun, even if the user does not re-enter the shell. Baking Bun into the updater would give bundled modules a privilege that flake-provided modules lack.

## Decision

Modules declare `stackpanel.hooks.<command>.<name>`. The command is one of `update`, `setup`, `codegen` (for `stack codegen build`), or `deploy` (for `stack deploy <app>`). Hooks belong to the apply path, not to inspection or Studio RPC. `--no-hooks` on the command or `STACKPANEL_NO_HOOKS=1` opts out.

**When a hook runs.** `phase = "pre"` runs before the primary action; `"post"` (the default) runs after success, not as an unconditional cleanup step. Within a phase the CLI runs hooks sequentially by ascending `priority` (default `100`), then module ID (unowned first), then name. `enable = false` removes a hook. `workingDir` defaults to the project root; an explicit directory must be nonempty, project-relative and free of `..` segments. The runner also rejects a directory resolving through a symlink outside the project. `when.fileExists` requires **all** listed paths to exist; relative paths are resolved from that working directory. An unmet condition skips the hook before realization. `timeout` is in seconds (default `300`, `0` disables it); a failed hook stops the operation unless `continueOnError = true`. A failed post-hook does not undo the command.

**What crosses the Nix/Go boundary.** Each enabled hook supplies exactly one implementation: inline `exec`, shell source `path`, `scriptRef` naming an existing `stackpanel.scripts` package, or `scriptPackage` with a main executable. Nix wraps the first two with `pkgs.writeShellApplication`, including the declared `runtimeInputs`. All four produce a descriptor in `hooksList` with an ID (`command:name`), policy fields, an executable `scriptPath` and its `scriptDrvPath`. The CLI JSON exports descriptors as `hooks`, never shell text to interpret. Go executes the program directly. It batches the distinct missing outputs needed for the current phase through `reconcile.RealizeOutputs`; dry runs neither build nor execute them. Global evaluation (`isGlobalEval = true`) returns an empty list without instantiating hook derivations. There is no seventh `moduleOutputs` category: `files`, `scripts`, `tasks`, `services`, `packages` and `healthchecks` retain their meanings. No change to `packages/proto` is required.

**Which project's hooks run.** The common loader prefers the shell's `STACKPANEL_CONFIG_JSON` only when `samePath` matches `STACKPANEL_ROOT` to the requested project (including symlink aliases). It then looks for cached `stackpanel.json` in the matching shell state directory or the project's `.stack/profile` and `.stack/state`. A selected cache with `"hooks": []` declares no hooks; a legacy snapshot without the key is a cache miss, not an empty declaration. Without a usable snapshot, `nixeval.EvalOnce` requests just the command's entries from `stackpanelFullConfig.hooksList` in a Stackpanel flake. Linked module inputs bypass the cache so local edits take effect. Deploy includes the filtered list in its existing config evaluation rather than evaluating the project again.

**Cancellation.** The runner gives the executable its own process group (`Setpgid`) and ties realization and execution to a context cancelled by `SIGINT` or `SIGTERM`. On cancellation or deadline it kills the active hook's process group, not only its shell. `STACKPANEL_ACTION=1` makes a `scriptRef`'s generated timeout wrapper use `timeout --foreground`, keeping the wrapped subprocesses in that group. These are lifecycle controls, not a sandbox: a trusted project module still runs as the invoking user.

| Command | Boundary |
| --- | --- |
| `update` | `--check`, `--notice` and `--self-only` never run project hooks. Failure to **discover** pre-hooks warns and allows the update to repair a broken flake. If `flake.lock` changes, discover post-hooks from the updated flake; an ordinary refresh failure warns and uses a usable cache, or skips if none exists. With no lock change, reuse a successful initial discovery. |
| `setup` | Show runnable hooks with proposed changes; pre-hooks run after confirmation and post-hooks after successful application. Dry-run previews hooks; JSON diagnosis does not execute them. |
| `codegen build` | Warn and continue on discovery errors so Docker builds that have codegen inputs but lack Nix still work. A discovered hook that fails is subject to the normal failure policy. Exporting configuration is not a hook trigger. |
| `deploy <app>` | Bracket the selected backend's deployment with hooks for the target app and environment. A dry run does not execute hooks. |

The built-in Bun module declares `stackpanel.hooks.update.bun-install` (`update:bun-install`), a post-hook enabled by default when `stackpanel.bun.install.enable` is true and the Bun module is active for Bun apps. It runs the workspace installer even if the shell-entry checksum is current, and leaves the JavaScript module's checksum alone when that module owns shell installation. This is an ordinary module hook, not special handling in `stack update`.

## Consequences

Bundled, project and flake-provided modules share ordering, opt-out, cancellation and failure semantics. A caller can distinguish validation before mutation from synchronization after success. Cached discovery avoids requiring a fresh Nix evaluation on every invocation; conversely, a missing executable can incur realization cost on the first run. Project selection and the cache refresh rule matter because a stale descriptor can point to a valid but obsolete executable. Operators must still trust the selected modules and account for partial effects if a command or post-hook fails.

## Alternatives considered

- **Per-command options or hard-coded callbacks:** each command would need its own ordering, timeouts and failure policy, and each new integration would require CLI work.
- **Raw shell strings in JSON:** this would move evaluation and quoting into Go and leave executable dependencies implicit. A store executable carries its runtime inputs and can be realized by derivation path.
- **Reuse Studio actions or tasks:** an RPC action is an explicit invocation with declared capabilities; a task is a build/pipeline unit. Neither implies permission or an obligation to run before or after a CLI mutation. A hook may reuse a script without changing those contracts.
- **Post-only hooks:** sufficient for dependency installation, but too late to perform a check that must prevent a deployment or setup mutation.

## References

- [0009 — Flake-native modules and declared capabilities](./0009-modules-are-flake-inputs.md)
- [Hook options](../../nix/stackpanel/core/options/hooks.nix), [descriptor construction](../../nix/stackpanel/lib/hooks.nix) and [CLI JSON projection](../../nix/stackpanel/core/cli.nix)
- [Cache selection](../../apps/stackpanel-go/pkg/nixeval/eval.go), [hook discovery](../../apps/stackpanel-go/internal/cmdhooks/loader.go) and [runner](../../apps/stackpanel-go/internal/cmdhooks/runner.go)
- [Update command](../../apps/stackpanel-go/cmd/cli/update.go) and [Bun module declaration](../../nix/stackpanel/modules/bun/module.nix)
