@AGENTS.md

## Patterns

### Core vs. Extractable Modules

| Core | Extractable module / plugin |
| --- | --- |
| Defines shared contracts and project-wide rules, such as CLI hooks and pure evaluation. | Uses those contracts to integrate a tool, such as bun2nix, and owns its pins and patches. |

Keep in-tree modules extractable without a core patch. See the [module author guide’s decision table](apps/docs/content/docs/extensions/writing-extensions.mdx#core-vs-extractable-module) and [ADR-0013](docs/adr/0013-core-vs-extractable-modules.md) for the boundary and its rationale.
