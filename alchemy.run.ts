import * as Cloudflare from "@alchemy.run/cloudflare";
import {
  loadDeployEnv,
  resolveDeployStage,
  selectStateBackend,
} from "@stackpanel/infra/lib/deploy";
import { NeonProject, neonProviders } from "@stackpanel/infra/resources/neon";
import * as Alchemy from "alchemy";
import * as Output from "alchemy/Output";
import * as Effect from "effect/Effect";
import * as Layer from "effect/Layer";
import * as Redacted from "effect/Redacted";

const PROJECT = "stackpanel";

// apps/web/vite.config.ts gates its workerd SSR resolve conditions and require
// banner on ALCHEMY=1 (Alchemy's programmatic Vite build does not set it).
process.env.ALCHEMY ??= "1";

// `appEnv` is our SOPS namespace (`prod` | `staging` | `dev`); `stage` is what
// Alchemy itself sees and mirrors into `Stage`. Both derive from one source of
// truth so the secrets we decrypt match the resources we provision.
const deployStage = resolveDeployStage();
const { appEnv } = deployStage;

// Decrypts the per-app SOPS payload + cross-cutting `deploy` scope
// (CLOUDFLARE_*, NEON_API_KEY, BETTER_AUTH_SECRET, POLAR_*, AWS_SANDBOX_*, …)
// and injects them into process.env before providers initialize.
await loadDeployEnv("web", appEnv);

// Custom docs hostname per stage:
//   production => docs.stackpanel.com
//   staging    => docs.staging.stackpanel.com
//   PR / other => workers.dev (zone wildcard is `*.stackpanel.com`, so
//                 `docs.pr-N.stackpanel.com` is not covered)
const docsHostnameFor = (stage: string): string | undefined => {
  if (stage === "production") return "docs.stackpanel.com";
  if (stage === "staging") return "docs.staging.stackpanel.com";
  return undefined;
};

const program = Effect.gen(function* () {
  const stage = yield* Alchemy.Stage;
  const label = stage.replaceAll("_", "-");
  const appBaseUrl =
    stage === "production"
      ? "https://stackpanel.com"
      : stage === "dev"
        ? "http://localhost:3001"
        : `https://${label}.stackpanel.com`;

  const db = yield* NeonProject("postgres", {
    name: `${PROJECT}-${stage}`,
    region: "aws-us-east-1",
    pgVersion: 17,
    databaseName: `web_${stage}`,
    roleName: `${PROJECT}-web-owner`,
  });

  const docsHostname = docsHostnameFor(stage);

  // Website.Nextjs loads OpenNext from @alchemy.run/frontend-frameworks.
  // Keep `bun run build` and the static cache adapter in open-next.config.ts;
  // an openNext.buildCommand here would override that native config.
  const docs = yield* Cloudflare.Website.Nextjs("Docs", {
    rootDir: "apps/docs",
    name: `${PROJECT}-docs-${stage}`,
    memo: {
      include: [
        "src/**",
        "content/**",
        "public/**",
        "package.json",
        "next.config.mjs",
        "open-next.config.ts",
        "source.config.ts",
        "tsconfig.json",
        ".build-info",
      ],
    },
    ...(docsHostname !== undefined ? { domain: docsHostname } : {}),
    assets: {
      htmlHandling: "auto-trailing-slash",
      notFoundHandling: "none",
      runWorkerFirst: false,
    },
    compatibility: {
      date: "2026-05-12",
      flags: [
        "nodejs_compat",
        "nodejs_compat_populate_process_env",
        "global_fetch_strictly_public",
      ],
    },
  });

  const fallbackDocsProxyUrl =
    docsHostname !== undefined ? `https://${docsHostname}` : "https://docs.stackpanel.com";

  // Production binds both apex stackpanel.com (marketing) and
  // local.stackpanel.com (studio). Preview/staging use `${label}.stackpanel.com`
  // under the `*.stackpanel.com` wildcard.
  const webDomain =
    stage === "dev"
      ? undefined
      : stage === "production"
        ? {
            name: "local.stackpanel.com",
            aliases: ["stackpanel.com"],
          }
        : `${label}.stackpanel.com`;

  const web = yield* Cloudflare.Website.Vite("TanstackStart", {
    rootDir: "apps/web",
    name: `${PROJECT}-web-${stage}`,
    ...(webDomain !== undefined ? { domain: webDomain } : {}),
    compatibility: {
      date: "2026-03-17",
      flags: ["nodejs_compat"],
    },
    env: {
      DATABASE_URL: Output.map(db.connectionUri, (uri) => Redacted.make(uri)),
      BETTER_AUTH_SECRET: Redacted.make(process.env.BETTER_AUTH_SECRET ?? ""),
      BETTER_AUTH_URL: process.env.BETTER_AUTH_URL ?? appBaseUrl,
      CORS_ORIGIN: process.env.CORS_ORIGIN ?? appBaseUrl,
      STACKPANEL_DEPLOY_ENV: stage,
      POLAR_ACCESS_TOKEN: Redacted.make(process.env.POLAR_ACCESS_TOKEN ?? ""),
      POLAR_WEBHOOK_SECRET: Redacted.make(process.env.POLAR_WEBHOOK_SECRET ?? ""),
      POLAR_SUCCESS_URL: process.env.POLAR_SUCCESS_URL ?? `${appBaseUrl}/dashboard/billing`,
      POLAR_PRO_PRODUCT_ID_PRODUCTION: process.env.POLAR_PRO_PRODUCT_ID_PRODUCTION ?? "",
      POLAR_FREE_PRODUCT_ID_PRODUCTION: process.env.POLAR_FREE_PRODUCT_ID_PRODUCTION ?? "",
      DOCS_PROXY_URL: Output.map(docs.url, (url) =>
        url ? url.replace(/\/$/, "") : fallbackDocsProxyUrl,
      ),
      AWS_ACCESS_KEY_ID: Redacted.make(process.env.AWS_SANDBOX_ACCESS_KEY_ID ?? ""),
      AWS_SECRET_ACCESS_KEY: Redacted.make(process.env.AWS_SANDBOX_SECRET_ACCESS_KEY ?? ""),
    },
  });

  return {
    webUrl: web.url,
    docsUrl: docs.url,
  };
});

const providers = Layer.mergeAll(Cloudflare.providers(), neonProviders());

export default Alchemy.Stack(
  PROJECT,
  {
    providers,
    // Local dev uses filesystem state; CI previews/staging/prod use the shared
    // Cloudflare-hosted state store so destroy jobs see current resource IDs.
    state: selectStateBackend(deployStage),
  },
  program,
);
