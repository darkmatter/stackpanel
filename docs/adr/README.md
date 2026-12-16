# Architecture Decision Records

This directory contains Architecture Decision Records (ADRs) for the
stackpanel monorepo. Each ADR captures a significant decision — its
context, the choice made, the consequences, and the alternatives
considered — at the moment we made it. ADRs are immutable: when we
revisit a decision we add a new ADR that supersedes the previous one
rather than editing history.

## Convention

- Filenames follow `NNNN-kebab-case-title.md`, where `NNNN` is a
  zero-padded sequential 4-digit number. The next ADR is whichever
  number is one higher than the highest existing file.
- The first H1 inside the file is the title (matches the filename).
- Each ADR has the following sections, in order:
  - **Status** — Proposed | Accepted | Superseded by NNNN | Deprecated.
  - **Date** — `YYYY-MM-DD`.
  - **Context** — what's the problem, why now.
  - **Decision** — the actual choice, in present tense.
  - **Consequences** — pros, cons, risks, follow-ups.
  - **Alternatives considered** — every realistic option we rejected and
    why.
  - **References** — links to related code, commits, PRs, issues.

## Index

- [0001 — Runtime secrets are decrypted via `@gen/env`, not forwarded as Worker env vars](./0001-runtime-secrets-via-gen-env-loader.md) — _Superseded by 0003_
- [0002 — Database migrations are applied programmatically at app startup, not via `drizzle-kit push`](./0002-runtime-startup-migrations.md)
- [0003 — Build-time env injection with `effect/Config` for typed redacted access](./0003-build-time-env-injection-with-effect-config.md)
- [0004 — The local agent API is Connect, organized as versioned domain services](./0004-agent-api-on-connect.md)
- [0005 — Agent requests select their project per request](./0005-per-request-project-selection.md)
- [0006 — `.stack/` is the single stackpanel directory, with one config file and JSON machine data](./0006-single-stack-directory.md)
- [0007 — Deploy backends are options; collisions are guarded and internals shared](./0007-deploy-backends-are-options.md)
- [0008 — Conventions when generating files](./0008-generated-files.md)
- [0009 — Module distribution is flake-native; Studio extensions use declared capabilities](./0009-modules-are-flake-inputs.md)
- [0010 — Module UI uses a shared component catalog](./0010-module-ui-component-catalog.md)
- [0011 — Nix widget options come from the Studio catalog](./0011-nix-widget-options.md)
- [0012 — Modules hook into mutating CLI commands](./0012-module-command-hooks.md)
- [0013 — Core vs. extractable modules](./0013-core-vs-extractable-modules.md)
