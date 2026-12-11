- 2026-11-07 CI-green task: root cause infra (arc-ubuntu image lacked node; gitops 2353f29 image build failed on curl timeout). Agent reran full image build, pushed empty commit e71f3eac to main; all 4 runs green via run_watch. No code written, nothing reinvented. Silent.
- 2026-11-24 EnvLoadError: traced to Dependabot PR #74 deploy (no Actions secrets). Fix ef1d86d4 skips deploy/destroy when github.actor==dependabot[bot]; actionlint ok; main runs green except dynamic 'Dependabot Updates' (needs docker, arc-ubuntu has none; pre-existing, disclosed to user). Skipping beats exposing age key as Dependabot secret (malicious dep risk). Fix unverified on a real Dependabot run; disclosed. Silent.

## 2026-12-05 commit proposal (repomatch + apex domain)
- Split by file is clean: apex hunks isolated in apps/options.nix, core/options/apps.nix, app-commands, bun, dns, config.ts; addons.nix holds match + unrelated choice/question examples (minor).
- Summaries use past tense/capitalized ("Added", "Fixed"); repo convention is lowercase imperative (`feat: add ...`). Advised.
- Noted (not raised, out of scope for commit task): apex domain logic duplicated in apps/options.nix + core/options/apps.nix + 2 portlessName copies instead of nix/stackpanel/lib.

## 2026-12-07 commit proposal (alchemy consolidation)
- Agent proposed a single refactor(infra) commit; staged set also has an unrelated flake.lock bump (6 inputs), the nodejs_22 removal in .stack/config.nix, and the advisor log. deploy-docs.yaml was renamed to deploy.yaml. Summary was past tense again. Advised split_commit plus a lowercase imperative summary.

## 2026-12-07 commit proposal (root alchemy entrypoint, follow-up)
- Split (code vs advisor log) fine. Commit 1 typed refactor but swaps selectStateBackend(stage) -> Cloudflare.state() for all stages: local dev loses filesystem state (behavior change). selectStateBackend in packages/infra/src/lib/deploy.ts now has no callers. Advised noting both in details.

## 2026-12-07 commit proposal (stack update command)
- Split (feature vs advisor log) fine. Both summaries past tense again ("Added ..."); conventional commits expect lowercase imperative ("add stack update command with direnv notices"). Third time this recurs.
- Side note: update check is wired twice (direnvrc `_stackpanel_check_updates` after use_nix and cli.nix shellHook under DIRENV_IN_ENVRC); __STACKPANEL_UPDATE_NOTICED is not exported from the shellHook, so the guard may not dedupe → possible double banner. Not commit-scope.

## 2026-12-07 commit proposal (global agent service + apex domain)
- 3-way split (agent feature / domain consolidation / advisor log) sound. Commit 2 typed `refactor` but drops local.stackpanel.com host + cross-subdomain cookies (behavior change) → advised feat/chore(infra), maybe `!`. Summaries past tense again (4th time). Spec doc edit mixes both themes; sits in commit 1.

## 2026-12-07 — commit proposal: setup agent credentials
- The proposal "feat(stackpanel-go): Added Pi credential prompts during setup" is too narrow. `ensureSetupAgentCredentials` also prompts for keys when the agent is codex, claude, or auto, and persists them to ~/.config/stackpanel/credentials.json. Advised a broader summary.
- Checked file permissions: writeSetupJSON uses os.CreateTemp (0600) inside a 0700 directory, so the plaintext key file is not world-readable. No duplicated logic found; it reuses the existing readSetupJSON/writeSetupJSON helpers and userconfig.GetConfigPath.

## 2026-12-07 commit proposal (setup agent credentials + service install)
- 3-way split (credentials/models feature, service-install takeover fix, advisor log) sound; groupings match file coupling. Summaries past tense + capitalized again ("Added", "Replaced", "Logged"), 5th recurrence; AGENTS.md examples use lowercase imperative. Advised rewording.
- 2026-12-11 studio/setup 428 fix: agent claims Go scoping tests pass but TestProcessComposePortAndCachesAreProjectScoped fails (PC_PORT_NUM theory disproven, no baseline). No live browser check of /studio/setup. Advised baseline via stash + browser repro.
