# Design: Providing Bun workspace dependencies from Nix

**Status**: Draft proposal — not implemented  
**Date**: 2026-12-15

## Problem Statement

Stackpanel can build a Bun application with Nix-fetched dependencies, but entering its devshell does not use those dependencies. A fresh checkout can contact the registry; a warm checkout can conceal a stale `bun.nix`. We want a developer to enter a workspace, install locked third-party packages offline once the Nix cache is available, and edit a `workspace:*` package without rebuilding a derivation. An immutable, preinstalled tree is a different requirement, useful for CI but harder to reconcile with a live monorepo.

**Recommendation:** make the choice explicit. Ship an opt-in **cache** mode first: Nix provides package contents and Bun lays out a local `node_modules`. Retain today's installer as the default. Reserve **store** mode for users who need a preinstalled tree and can accept its restrictions.

## Current State

- **Builds already use V2.** [`mkBunPackage`](../../nix/stackpanel/modules/bun/module.nix) selects an app-local `bun.nix` if present, otherwise the root workspace's. It passes `fetchBunDeps` and `bun2nix.hook` to the app derivation, requests an offline frozen install, suppresses lifecycle processing and strips install scripts from workspace manifests in the build copy. This is an app artifact, not the devshell's `node_modules`. Evaluating its cache can instantiate a fetch derivation for each registry package; the module deliberately keeps it behind the app build provider.
- **Shells use the host installer.** The [Bun shell hook](../../nix/stackpanel/modules/bun/shell-hook.nix) adds `node_modules/.bin` to `PATH`. The [install script](../../nix/stackpanel/modules/bun/install-script.nix) runs `bun install` unless its Bun-version/lock-digest stamp matches. Network access is allowed by default; `install.offline` selects Bun's local cache, not the Nix-built cache. If the optional JavaScript pack owns shell installation, Bun does not install again. The existing [update hook](../adr/0012-module-command-hooks.md) forces the install; it does **not** explicitly regenerate `bun.nix`.
- **Presence is not freshness.** `bun.lock` drives Bun; `bun.nix` describes the fetches Nix should perform. The current `doctor.bun.lockfile-exists` check can find a file but cannot detect drift. The generated app `postinstall` calls bare `bun2nix`, which at this pin writes to stdout unless given `-o`. Both web and docs also [opt out of generated app manifests](../../.stack/config.apps.nix). Neither path is a contract to keep the workspace's checked-in `bun.nix` current.
- **Order matters on first entry.** Both Bun and [`write-files`](../../nix/stackpanel/files/default.nix) contribute to `devshell.hooks.main`. An install needs workspace manifests, including generated ones, before it starts; sharing a phase is not an ordering guarantee. The [per-hook timeout](../../nix/stackpanel/core/options/devshell.nix) defaults to **5 seconds**. A cold install can be interrupted before its stamp is written.
- **This is a real monorepo.** The [root manifest](../../package.json) defines a catalog and pins tools including `workerd` and `rolldown`. [Web](../../apps/web/package.json) uses Vite and workspace dependencies; [docs](../../apps/docs/package.json) uses Next.js, catalog and workspace references, and a `fumadocs-mdx` postinstall. A successful install alone does not prove hot reload, native binaries, generated files, or writable framework caches work.

### What the pinned `bun2nix` provides

[`flake.lock`](../../flake.lock) pins `nix-community/bun2nix` at `0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729`. The [V2 migration guide](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/docs/src/v2-update-guide.md) explicitly removes V1's `mkBunNodeModules`. There is **no finished tree to link** in its replacement:

1. `bun2nix -o bun.nix` describes the dependencies from `bun.lock`. [`fetchBunDeps { bunNix = …; }`](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/fetch-bun-deps.nix) fetches and processes package contents and joins entries into `$out/share/bun-cache`, in Bun's cache layout. This is a substitutable Nix output. Realizing a cold cache can still need the network.
2. In a build, [`bun2nix.hook`](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/mk-derivation/hook.sh) creates a temporary `BUN_INSTALL_CACHE_DIR` and copies the cache entries into it. `bunNodeModulesInstallPhase` calls `bunResolveCatalogRefs`, then `bun install` with `--ignore-scripts`. The resolver rewrites `catalog:` references in the **build copy** of the lockfile and workspace manifests to locked versions (or `workspace:*` for workspace packages): otherwise Bun can attempt registry resolution even with a populated cache. The install phase also removes `patchedDependencies` metadata because the cache packages were patched already.
3. Unless `dontRunLifecycleScripts` is set, `bunLifecycleScriptsPhase` makes `node_modules` writable and runs a second install without `--ignore-scripts`. That choice matters for native tools and postinstall-generated files. The [hook's platform defaults](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/mk-derivation/hook.nix) select the isolated linker, adding `--backend=symlink` on Darwin. This is evidence about the **sandbox installer**, not host framework compatibility.

Stackpanel's [overlay](../../nix/flake/overlays.nix) pins Bun 1.4.2 and patches the pinned converter to accept `lockfileVersion` **1 or 2**, rather than only 1. Use that patched `pkgs.bun2nix` for both regeneration and drift checks; an unrelated global converter may reject a new 1.4 lockfile.

## Design Alternatives

| Option | What Nix provides | What happens in the checkout | Main trade-off |
| --- | --- | --- | --- |
| **A — Cache** | Package contents in `share/bun-cache` | Bun performs an offline, frozen install into a local tree. Workspace links target live source. | Least change to development; still pays for a local install and must handle catalogs without editing source manifests. |
| **B — Store** | Cache **and** a per-system derivation containing an installed tree | A host-side symlink farm exposes third-party packages and reconnects workspaces to the checkout. No host `bun install` on entry. | Suits reproducible CI shells; immutable packages, resolver realpaths, per-workspace links and native tools complicate development. |
| **C — Hybrid (recommended)** | Select A or B explicitly, or neither | `mode = "impure"` preserves existing behavior; `"cache"` is the first opt-in; `"store"` is a later opt-in. | One interface and lockfile policy without requiring the most fragile layout for everyone. |

Here `impure` describes the **runtime installer**, not Nix evaluation. No option requires `--impure`, import-from-derivation, or reading a user's home directory during evaluation.

## Proposed API and Mechanics

Proposed `stackpanel.bun.nodeModules` options, shown with the recommended **cache-mode configuration** rather than the compatibility default:

```nix
stackpanel.bun.nodeModules = {
  mode = "cache";             # enum: impure (default), cache, store (Phase 3)
  bunNix = "bun.nix";         # project-relative path in the flake source
  linker = "isolated";        # enum: isolated, hoisted
  backend = "auto";           # enum: auto, symlink, copyfile
  runLifecycleScripts = false;
  autoPatchElf = pkgs.stdenv.hostPlatform.isLinux;
  useFakeNode = true;
  patchShebangs = true;
  overrides = {};             # Nix-only, keyed by bun.nix package key
  fallbackToImpure = false;
};
```

The last three fetch settings (`useFakeNode`, `patchShebangs`, `overrides`) and `autoPatchElf` map to [`fetchBunDeps` settings](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/docs/src/building-packages/fetchBunDeps.md). Linux ELF patching is a proposed default, **not** a guarantee that every binary runs. An addon requiring actual Node/V8 may need `useFakeNode = false`, native library inputs or a package-specific override. Keep functions and derivations out of public metadata. `stackpanel.bun.install.enable` remains the switch for automatic installation; selecting a mode must not install when it is off.

### Evaluation, shell entry and cache lifetime

1. Resolve `bunNix` against `self.outPath` and check `builtins.pathExists` **before** importing or passing it to `fetchBunDeps`. If a requested managed mode has no file in the flake source, warn with the path and remedy: run `bun2nix -o bun.nix` in the lockfile workspace and add the generated file to Git. Do not instantiate a broken cache or fail unrelated evaluation; keep the shell available for repair. The managed installer reports why it cannot install, rather than silently fetching from the registry.
2. Keep the computed cache in a private **top-level** `stackpanel._bunDeps` namespace and add `"_bunDeps"` to `stackpanel.lazyNamespaces`. [The serializer](../../nix/stackpanel/lib/serialize.nix) removes top-level names, not dotted paths. Key caches by lockfile and fetch settings: a shell and app using the same inputs can share one output without merging unrelated per-app locks. Do not interpolate its path into always-exported JSON, doctor scripts, or update-hook descriptors; doing so would force the derivation through the back door. Only selected build/shell consumers should request it; global evaluation should not touch it.
3. Run the managed installer **after `write-files`** (for example, `lib.mkAfter` in `devshell.hooks.main`). Give this hook its own `# stackpanel-timeout: 120`, not a larger timeout for every shell hook. Coordinate with the JavaScript pack so only one installer owns each workspace and stamp. A successful stamp should identify the Bun version, lock digest, cache output and layout/lifecycle policy. Failed/partial installs must not stamp success; an unchanged warm entry should do no install work.
4. Give only the managed install process a `BUN_INSTALL_CACHE_DIR`, **never the whole shell**. For example, the installer can receive `STACKPANEL_BUN_CACHE_DIR` pointing to the store cache, stage its entry links in a writable directory as upstream does, and invoke `BUN_INSTALL_CACHE_DIR="$install_cache" bun install --offline --frozen-lockfile --ignore-scripts` with the selected linker/backend. Do not assume that Bun can write cache metadata into the store. Ordinary `bun add` and `bun remove` in cache mode must continue to use the user's writable cache; the next sync updates `bun.nix`.
5. A cache is not a catalog resolver. Do **not** run upstream's manifest rewrites on the host checkout, even temporarily. For catalog/patch normalization, prepare a disposable, workspace-shaped install root containing the relevant manifests, lock, config, patches and local file inputs. Apply the pinned resolver there; preserve relative layout when materializing root and nested install trees and point workspace links back to the actual checkout. Never leave links into a deleted scratch directory. Run any opted-in workspace lifecycle work explicitly against its intended writable source; where scripts are required, document their inputs rather than treating arbitrary postinstalls as offline-safe. A frozen install must leave tracked manifests and `bun.lock` byte-identical. Validate this path before promoting cache mode beyond opt-in.

### Backend and workspace layout

`linker` chooses the dependency graph (isolated or hoisted); `backend` chooses how files from the cache are materialized. On macOS the usual `clonefile` path is a poor assumption for read-only store contents or across volumes; the [upstream hook guide](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/docs/src/building-packages/hook.md) suggests `copyfile` with the hoisted linker. For `auto`, trial `symlink` for Darwin isolated and `copyfile` for Darwin hoisted; compare with the platform default on Linux, where hardlinking across filesystems is not assured. `copyfile` costs space but avoids package realpaths pointing into the store and permits package-local writes. **Vite (`apps/web`) and Next.js (`apps/docs`) with `--backend=symlink` need verification on both macOS and Linux.** The sandbox flags are not evidence of a successful dev server, build, or HMR cycle.

Store mode would add a separate derivation, not point `node_modules` at `share/bun-cache`. Build from the dependency-relevant source (root and workspace manifests, lock, patches and local package inputs) with `bun2nix.hook`; a change only to ordinary workspace application source should not invalidate the dependency tree. Preserve layout-sensitive metadata; a native addon or local file dependency that consumes real source cannot be built from a manifest alone. Expose a shallow, **host-writable** directory farm: third-party entries reference the installed store output, `workspace:*` entries point to the live directories, and `.bin`, scopes, isolated peer layouts and nested workspace `node_modules` resolve from their consumers. A single root symlink to `$out/node_modules` does not meet this contract. Keep tool caches in writable directories; packages that must write inside their real store directory are not supported by a shallow link. Do not replace an unmanaged install tree destructively. To edit dependencies, switch out of store mode and use a writable tree.

### Update and drift policy

Extend the existing `update:bun-install` post-hook in managed modes; do not register a second competing installer. **Step 1:** run `bun install` in the lock-owning workspace, against the managed cache while in sync. If dependency resolution must change the lock, use the ordinary writable installer only under the explicit update/network policy; `install.offline` must not be overridden. **Step 2:** after a successful install, generate the matching `bun.nix` with the pinned `bun2nix -o bun.nix` (or the configured output); generate to a sibling temporary file and replace only on success and changed bytes. Regenerate if the lock changed **or** the existing conversion is missing/stale. Commit both inputs together. Shell entry is a consumer, not this mutating sync command.

Add `stackpanel.doctor.bun.bun-nix-in-sync` with `scope = "repo"`: convert the current lock to a temporary output from the same workspace and compare bytes with the tracked output. Report missing lock, missing conversion, conversion failure or mismatch separately. It must not install packages, rewrite tracked files, or carry a fix action; tell the operator which workspace and `stack update`/conversion command repairs it. An offline install failure alone is not proof of drift (a catalog, patch or platform binary can also fail). Default to reporting the failure and remediation; any `fallbackToImpure` or one-shot `STACKPANEL_BUN_IMPURE=1` escape hatch must be explicit, visible and respect offline policy.

## Phased Roadmap

| Phase | Deliverable | Acceptance gate (future checks, not results) |
| --- | --- | --- |
| 1 — Cache opt-in | Lazy shared cache, safe missing-file behavior, scoped installer, generated-file ordering, timeout and JS-pack coordination. | On macOS **and** Linux, start with no `node_modules` or user Bun cache. Realize the Nix cache, deny registry access and enter the shell; root and workspace bins must resolve, tracked manifests/lock must not change, and second entry must skip install. Check missing/untracked `bun.nix` gives a repair warning without breaking unrelated evaluation. |
| 2 — Synchronize and adopt | Two-step `stack update`, repo-scope doctor check, then opt this repo into cache mode. | Change a dependency in a disposable checkout with `bun add`: the normal writable cache must still work. Doctor should flag the stale conversion; update should synchronize both files and a second update should leave them unchanged. Run web/docs dev and build scripts with `symlink` and `copyfile` on both systems. Edit a linked workspace, observe reload, check framework cache writes and execute the native tools; distinguish any lifecycle inputs from backend failures. Keep `copyfile` available if a framework fails the symlink gate. |
| 3 — Store (optional) | Per-system installed-tree derivation plus host farm, only if there is demand for entry without `bun install`. | With host installation disabled, repeat the web/docs and native-tool checks; verify root and nested workspace links still resolve after editing live source, no link points into build scratch space, and nothing writes to the store. |

### Framework verification matrix

Use a disposable checkout per backend so a previous install cannot mask a broken link. Run these commands inside the project devshell on **both macOS and Linux**, first with `backend = "symlink"`, then with `backend = "copyfile"`. These are proposed acceptance checks, not recorded results. Change only the backend between runs; keep the lock, linker, lifecycle policy and app build inputs fixed.

| Consumer | Commands | What must be observed |
| --- | --- | --- |
| Web (Vite) | `bun run --cwd apps/web dev`, then separately `bun run --cwd apps/web build` | Load a page that uses a workspace dependency. Change visible text in that dependency: the running page must update without reinstalling. The production build must exit successfully without writes to store packages. |
| Docs (Next.js) | `bun run --cwd apps/docs dev`, then separately `bun run --cwd apps/docs build` | Load a docs page and exercise a component imported from a workspace. Its edit must reach the running page; Next.js must be able to populate its local cache and complete the build. Confirm that required Fumadocs generation actually ran rather than relying on files from a previous install. |

On a clean baseline, `git diff --exit-code -- bun.lock ':(glob)**/package.json' package.json` should exit zero immediately after the managed shell install. `bun pm cache` in the interactive shell should report the user's writable cache, not the store cache supplied to the installer. If either framework fails with `symlink` but passes with `copyfile` under otherwise identical inputs, record the failing command and resolver path before choosing an `auto` default.

## Open Decisions

| Question | Proposed starting point | What could change it |
| --- | --- | --- |
| How much to ship? | Cache in Phases 1–2; defer store. | A concrete consumer needs an immutable installed tree, not just offline inputs. |
| Default mode? | `impure` for compatibility; opt in per workspace. | Reliable cold and warm installs on both platforms before considering automatic selection. |
| Which module owns installation? | Bun owns managed modes; keep JavaScript-pack precedence in impure mode. | Agree on disabling the other install hook for the same directory without changing unrelated JS tooling. |
| What happens on drift? | Fail the managed install with a repair hint; no automatic network fallback. | An explicitly configured development escape hatch, never a silent CI behavior. |
| Which backend and lifecycle defaults? | Trial Darwin isolated `symlink`, retain `copyfile`; start with lifecycle scripts off. | Use the two-platform framework checks and actual required postinstalls, not the fact that an installer accepts a flag. |
