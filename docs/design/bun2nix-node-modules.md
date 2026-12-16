# Providing Bun workspace dependencies from Nix

Nix supplies **package contents**, not a finished `node_modules` tree. Bun installs those packages into the checkout, where `workspace:*` links can still point at editable source. A workspace opts into a Nix-backed shell install with one line:

```nix
stackpanel.bun.fetchBunDeps = { };  # Use the workspace's tracked bun.nix.
```

With neither a cache nor fetch arguments configured, shell entry still uses Bun's normal installer. A `bun.nix` on disk does **not** by itself opt the shell in. Nix app builds, by contrast, still use `bun.nix` by default. An offline Bun install can use an already realized cache; realizing that cache for the first time may require network access.

## The pass-through options

The [Bun module](../../nix/stackpanel/modules/bun/module.nix) uses upstream names and values rather than translating a second set of linker, backend, or lifecycle options. `stackpanel.bun.package` still selects the Bun executable; `stackpanel.bun.install.enable` (default `true`) controls automatic installation on shell entry and `stack update`.

| `stackpanel.bun` option | Type (default) | Meaning |
| --- | --- | --- |
| `bunDeps` | `nullOr package` (`null`) | Use this ready-made cache directly. Takes precedence over workspace `fetchBunDeps`. |
| `fetchBunDeps` | `nullOr (attrsOf anything)` (`null`) | Pass this open attribute set to `pkgs.bun2nix.fetchBunDeps`. For a project-relative workspace, `bunNix` defaults to its `bun.nix` in the flake source. For an absolute workspace directory, set `bunNix` explicitly. `{ }` requests a cache; `null` does not. |
| `bunInstallFlags` | `nullOr (listOf str)` (`null`) | Arguments for `bun install`. `null` selects the defaults for that installer; a list (even `[ ]`) replaces them. |

With default flags, a plain host install uses `--save-text-lockfile` for Bun ≥ 1.2 (`--yarn` for older Bun). A cached devshell install uses the platform linker/backend defaults below, plus `--frozen-lockfile --offline --ignore-scripts`. App builds default to the same platform flags plus `--frozen-lockfile --offline`; the sandbox hook handles lifecycle scripts separately.

Setting `stackpanel.bun.bunInstallFlags` **replaces the defaults wholesale** for plain and cached workspace installs and for app builds with no override. In a cached devshell install, a custom list drops `--ignore-scripts` just as it drops `--offline` and `--frozen-lockfile`. Include all three explicitly if you want an offline, frozen install that skips lifecycle scripts. There is no separate `install.offline` switch.

### How `mkBunPackage` chooses a cache

`stackpanel.apps.<name>.bun.{bunDeps,fetchBunDeps,bunInstallFlags}` have the same types and `null` defaults. They apply to that app's build, not to the workspace installer or sibling apps. These are Nix-only options in `stackpanel.appModules`, **not** fields in the Studio `schema.nix`.

1. **Explicit app override, either layout:** use the app's `bunDeps` first. Otherwise, if the app sets `fetchBunDeps`, use that argument set, defaulting its `bunNix` to the selected layout's `bun.nix`.
2. **Workspace layout, no app override:** when there is no `apps/<name>/bun.nix` (or equivalent under the configured app path), use the shared workspace cache: workspace `bunDeps`, then workspace `fetchBunDeps`. With neither set, workspace app builds share the default fetch from the repository's `bun.nix`, without enabling cached shell installs.
3. **App-local layout, no app override:** fetch from the app's own `bun.nix`. A prebuilt workspace `bunDeps` is not a cache for this independent lock. Inherit workspace fetch arguments such as `patchShebangs`, `nativeBuildInputs`, and `useFakeNode`, but **drop `bunNix` and `overrides`** before setting the app path. Override functions are keyed to exact entries in one lock; carrying a root-only key into an app build fails upstream's `assertEachOneOf`. Supply app-specific patches via the app's `fetchBunDeps.overrides`.

Flags resolve independently: app `bunInstallFlags`, then workspace `bunInstallFlags`, then the app-build defaults. For example, a bundler can use a different layout without fetching the workspace packages a second time.

[Infrastructure options](../../nix/stackpanel/integrations/infra/options.nix) reserve `stackpanel.infra.package.{bunDeps,fetchBunDeps}` and `infraModuleType.options.{bunDeps,fetchBunDeps}` as pass-through inputs for infra builders. At both scopes `bunDeps` takes a nullable cache package and `fetchBunDeps` takes a nullable set of fetch arguments. Setting them does not install or validate dependencies. Infra code generation, the MOTD, and serialization do not force either value.

## What the pinned `bun2nix` provides

[`flake.lock`](../../flake.lock) pins `nix-community/bun2nix` at `0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729`. Use the project's [overlaid converter](../../nix/flake/overlays.nix), which accepts lockfile versions 1 and 2. From the directory owning `bun.lock`, run `bun2nix -o bun.nix`. The [pinned CLI](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/programs/bun2nix/src/main.rs) prints the expression to **stdout** when `-o` is omitted; a bare `bun2nix` in `postinstall` does not update a file. Generated app postinstalls therefore specify `-o bun.nix`.

[`fetchBunDeps`](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/fetch-bun-deps.nix) takes an open argument set. It evaluates `bunNix` and produces `$out/share/bun-packages` and Bun's cache layout at `$out/share/bun-cache`. The arguments below belong **inside** `fetchBunDeps`, not alongside it:

| Argument | Upstream default | Purpose |
| --- | --- | --- |
| `bunNix` | Required upstream | Generated expression describing the packages to fetch. |
| `bunfigPath`, `npmrcPath` | `null` each | Optional registry configuration; matching `.npmrc` credentials take precedence. Do not put secret-bearing configuration in a flake source or store path. |
| `overrides` | `{ }` | Package-to-package functions. Every key must match a package key in this `bun.nix`. [`bun2nix.patchedDependenciesToOverrides`](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/fetch-bun-deps/patched-dependencies-to-overrides.nix) converts a `patchedDependencies` mapping into these functions. |
| `patchShebangs`, `autoPatchElf`, `nativeBuildInputs` | `true`, `false`, `[ ]` | Control shebang patching, ELF patching, and extra native build inputs when [preparing each package](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/fetch-bun-deps/build-package.nix). |
| `useFakeNode` | `true` | Use Bun-backed Node tooling; `false` selects [real Node alongside Bun](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/fetch-bun-deps/bun-with-node.nix). |

In a derivation, [`bun2nix.hook`](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/mk-derivation/hook.sh) takes `bunDeps`, copies `$bunDeps/share/bun-cache/.` into a writable temporary directory, and runs Bun with `bunInstallFlags`. Its [platform defaults](https://github.com/nix-community/bun2nix/blob/0f2a1f0b6f42cebe3b149bf62d38754c5e0e9729/nix/mk-derivation/hook.nix) are `--linker=isolated --backend=symlink` on Darwin and `--linker=isolated` on Linux. The first install suppresses scripts; a separate lifecycle phase can run them unless disabled. `mkBunPackage` disables that phase.

The hook also runs `bunResolveCatalogRefs` to resolve `catalog:` entries and removes `patchedDependencies` metadata because the cached packages can already include the patches. **These rewrites belong only in the sandbox build copy.** Neither shell entry nor `stack update` may apply them to tracked manifests or `bun.lock`.

## Shell entry and cache lifetime

- The [Bun shell hook](../../nix/stackpanel/modules/bun/shell-hook.nix) adds `node_modules/.bin` to `PATH`. `lib.mkAfter` orders it after [`write-files`](../../nix/stackpanel/files/default.nix) in `devshell.hooks.main`. That covers symlinks and whole files that need no adoption. Other files with `writer = "paths"`, `writer = "block"`, or `adopt != "none"` are reconciled by [`stack preflight run`](../../nix/stackpanel/core/cli.nix) in `devshell.hooks.after`. A Bun-generated `package.json` uses `writer = "paths"` and `adopt = "backup"`, so the first install can see an older manifest or none at all. If preflight changes a required manifest, `stack update` forces a fresh install.
- `# stackpanel-timeout: 120` gives the Bun hook two minutes without raising the timeout of other hooks. If the JavaScript pack is also enabled, disable its `languages.javascript.bun.install.enable` to let the Bun module own the cached shell install.
- If the selected `bunNix` is missing from the flake source, shell entry warns and skips the cached install rather than falling back to the registry. For the default path, run `bun2nix -o bun.nix` in the lock-owning workspace and `git add bun.nix` before re-entering the shell. If you set `fetchBunDeps.bunNix`, generate and add that file instead. A caller supplying `bunDeps` directly is responsible for its inputs.
- For a configured cache, `shell-hook.nix` exports `STACKPANEL_BUN_CACHE_DIR` as `${workspaceBunDeps}/share/bun-cache`, **the cache directory itself**, not the derivation root. With no cache it unsets the variable so a nested shell cannot reuse another workspace's export. The [installer](../../nix/stackpanel/modules/bun/install-script.nix) uses that path as `cache_src` unchanged and stages the entries in `<stateDir>/bun-cache/<sha256-of-cache_src>`, keyed by the full path string. The store path is not exported through `devshell.env`.
- The stage is writable so Bun can update its cache metadata, but its package entries still link to the store. It must persist beyond shell exit: with `--backend=symlink`, the installed `node_modules` can point into it. The installer reuses the stage for the same source and prunes older stages **only after a successful cached install**. If a new install fails, the previous stage remains available to existing links.
- Invoke `BUN_INSTALL_CACHE_DIR="$staged_cache" bun install …` **for that command only**. Never export `BUN_INSTALL_CACHE_DIR` into the interactive shell. `bun add`, `bun remove`, and `bun pm cache` must keep using the developer's normal cache. Stamp only successful installs; changing the lock, Bun version, cache, or effective flags invalidates the stamp.
- On shell entry, a failed cached install prints a warning and shell setup continues. It does not retry online. If the lock changed, follow the [update and drift policy](#update-and-drift-policy). If `bun.nix` already matches `bun.lock`, investigate catalog resolution, patches, or missing platform packages rather than regenerating the same cache.

## Update and drift policy

`stackpanel.hooks.update.bun-install` forces a workspace install even when the shell-entry stamp matches. It reads `${STACKPANEL_BUN_CACHE_DIR:-}` **at runtime**. An existing directory selects the cached installer; an unset or empty variable selects the plain installer. If the variable names a missing directory, the installer warns and uses the plain flags. The hook descriptor has no evaluation-time reference to `sp.bun.bunDeps` or `sp.bun.fetchBunDeps`, not even a null check.

After a successful install, `stack update` (`syncBunNix = true`) syncs the workspace conversion when `bun.lock` exists and either `bun.nix` already exists or a runtime cache is active. A failed **plain** install stops before conversion. The pinned `bun2nix -o` writes to a temporary file alongside `bun.nix`. A new or changed result is set to mode `0644` and atomically renamed into place; identical bytes leave the file untouched, and a failed conversion leaves the previous file intact. To bootstrap a workspace with neither a conversion nor a runtime cache, run `bun2nix -o bun.nix` and `git add bun.nix`.

If `bun.lock` changes and the old cache cannot satisfy the offline install, **`stack update` still runs the conversion**. The install hook still returns nonzero: a regenerated `bun.nix` is not a successful install. Add `bun.nix` to Git if it is new, then run `direnv reload` (or exit and re-enter the devshell) to select the updated cache and retry `stack update`. To install with your normal writable cache instead, run plain `bun install` in the workspace. Review and commit the changed `bun.nix` with `bun.lock`.

`stackpanel.doctor.bun.bun-nix-in-sync` uses `scope = "repo"`, `severity = "warning"`, `timeout = 15` seconds and **no `fixCommand`**. It converts to temporary output and compares bytes without installing packages or editing the checkout. Missing lock, missing `bun.nix`, conversion failure and differing output need distinct diagnostics. `stack doctor` observes; `stack update` or `bun2nix -o bun.nix` repairs.

Both commands operate on **`bun.lock` and `bun.nix` in the configured workspace**. They do not walk every app-local lock, rewrite a custom `fetchBunDeps.bunNix` path, or inspect an externally supplied `bunDeps`. For an independent app lock, run the pinned `bun2nix -o bun.nix` in that app's directory. If you deliberately named its conversion differently, pass that path to `-o` instead.

A clean `stack doctor` comparison means the workspace files agree. It does not mean this shell has reloaded its cache or that the packages build successfully.

## Evaluation boundary

Asking whether `bunDeps != null` can be as expensive as asking for the cache. Even weak-head evaluation of `fetchBunDeps` can force `callPackage bunNix` and inspect every package key and store path: thousands of fixed-output derivations for a large lock. Keep the workspace result lazy and share it between the selected workspace app build and the configured shell. Evaluation stays pure and requires no import-from-derivation.

The Bun module and infra codegen each declare `stackpanel.lazyNamespaces = [ "**.bunDeps" "**.fetchBunDeps" ];` when imported. In `stackpanel.lazyNamespaces`, a bare name such as `"go"` skips only the `stackpanel.go` root; it does not hide `apps.<name>.go` or `languages.go`. A `"**.<key>"` selector matches that exact attribute name at any depth, including the root and records inside lists. The two Bun selectors therefore protect workspace, app, and infra cache inputs without hiding their sibling settings.

| Boundary | Rule |
| --- | --- |
| [`serialize.nix`](../../nix/stackpanel/lib/serialize.nix): `projectState`, `projectConfig` | At the root, skip bare root names and keys selected by `"**.<key>"`. In nested records, `filterSerializableWithSkip` skips only the any-depth keys from `lazyNamespaces`, not the bare root names. Match keys **before** `canAccess` or `tryEval` can force their values. No Bun-specific keys are hardcoded in the serializer. |
| `devshell.env`, `hooksList`, `deployConfigExpr`, `stackpanelSpeculate` | Config export includes `devshell.env`; hook listing can materialize script derivation paths. Neither may interpolate or probe the cache. Only the selected shell hook supplies its path; update and doctor operate on runtime paths/files. Deploy metadata and speculation must not open `bun.nix`. |
| [`infra/codegen.nix`](../../nix/stackpanel/integrations/infra/codegen.nix), `motd.features` | Do not count modules with `bunDeps`, inspect fetch arguments, or emit a “Deps validated” badge based on their presence. Even a null check for a display string can instantiate the dependency graph. |
| `isGlobalEval = true` | Do not select the project shell or app build providers. Global inventory, panels, and assertions must be obtainable without touching `bunDeps`, `fetchBunDeps`, or `bun.nix`. |

A useful regression check is an unused `bunDeps = throw "forced"`: the state/config exports, hook listing, deploy metadata, speculation, MOTD and global evaluation must still succeed. Only requesting a consumer of that cache should expose the error.

## Open verification items

**`--backend=symlink` needs verification** on both macOS and Linux for `apps/web` (Vite) and `apps/docs` (Next.js / Fumadocs). On a clean install, run each app’s `dev` and `build` scripts, edit a linked workspace package and observe hot reload, exercise native tools and Fumadocs generation, and check that framework caches are writable. Exit the shell and check that installed links still resolve. If a bundler rejects symlinked store targets, this full replacement list switches to `copyfile` while retaining the cached devshell install’s offline, frozen, and no-script flags:

```nix
bunInstallFlags = [ "--linker=hoisted" "--backend=copyfile" "--frozen-lockfile" "--offline" "--ignore-scripts" ];
```

For a failure in a **dev server**, set this on `stackpanel.bun`: both dev servers consume the workspace install. For a failure only in a **Nix app build**, set it on `stackpanel.apps.<name>.bun` to leave other builds and the devshell unchanged.

**Catalogs and patches are also unverified on the host.** Test whether Bun 1.4.2 can install `catalog:` references and `patchedDependencies` directly against the staged cache, with registry access denied. Check the installed versions and patched behavior; on a clean baseline, `git diff --exit-code -- bun.lock package.json ':(glob)**/package.json'` must stay empty. A passing sandbox build does not answer this question because it uses rewritten inputs. Do not work around a failure by editing tracked files.

A hermetic, Nix-store `node_modules` tree with a host symlink farm is a separate, optional follow-up **only if read-only CI shells need a preinstalled tree**. It is not the cache layout, a current install mode, or a reason to change these pass-through options.
