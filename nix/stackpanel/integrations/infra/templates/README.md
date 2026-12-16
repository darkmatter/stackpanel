# Infra Templates

TypeScript sources that `codegen.nix` copies into the generated infra package
(`packages/gen/infra` by default). They target Alchemy v2 and Effect 4.

| Template | Generated file | Notes |
|----------|----------------|-------|
| `infra.tpl.ts` | `src/index.ts` | Module helpers (`make`, `inputs`, `json`). `__PROJECT_CONFIG__` is replaced with the project config JSON. |
| `outputs.tpl.ts` | `src/outputs.ts` | Writes synced outputs to chamber, SOPS or SSM. |
| `aws.tpl.ts` | `src/aws.ts` | AWS lookups made while planning (AMIs, default VPC, SSM). |
| `ec2-lifecycle.tpl.ts` | `src/resources/ec2-lifecycle.ts` | Pure helpers for the EC2 instance resource. |
| `ec2-instance.tpl.ts` | `src/resources/ec2-instance.ts` | EC2 instance resource and provider. |
| `upstash-redis.tpl.ts` | `src/resources/upstash-redis.ts` | Upstash Redis resource and provider. |

All templates except `infra.tpl.ts` are copied verbatim. They import each
other with relative paths and import modules as `@stackpanel/infra/*`, which the
generated `tsconfig.json` maps to `./src`.

## Checking changes

The templates only typecheck inside the generated package. After editing one,
regenerate the package (enter the devshell) and run:

```sh
cd packages/gen/infra && bun run typecheck
```

## Adding a template

1. Add `foo.tpl.ts` here.
2. Add it to `staticTemplates` in `codegen.nix` with its generated path.
3. If the stack needs a new provider for it, add the provider to the
   `providers` layer in the generated `alchemy.run.ts`.
