import { checkout, polar, portal, webhooks } from "@polar-sh/better-auth";
import { db, runMigrations } from "@stackpanel/db";
import type { BetterAuthPlugin } from "better-auth";
import { betterAuth } from "better-auth";
import { drizzleAdapter } from "better-auth/adapters/drizzle";
import { organization } from "better-auth/plugins";
import {
  corsOrigin,
  betterAuthUrl,
  polarSuccessUrl,
  polarWebhookSecret,
  presentRedacted,
  presentString,
} from "./config";
import { polarClient } from "./lib/payments";
import { polarProducts } from "./lib/polar-products";
import { polarSubscriptionCallbacks } from "./lib/polar-webhooks";

// Apply file-based Drizzle migrations from `@stackpanel/db` before any
// auth-bound query runs. We do this at module-evaluation time (top-level
// await) so the per-isolate boot order is always:
//   1. import @stackpanel/db   → drizzle client + bundled migrations available
//   2. await runMigrations(db) → __drizzle_migrations is up-to-date
//   3. betterAuth({...})       → drizzle adapter is safe to construct & query
// See `docs/adr/0002-runtime-startup-migrations.md` for the full rationale.
//
// `runMigrations` is internally cached + serialized via `pg_advisory_lock`,
// so concurrent isolates cooperate. We guard on a configured connection
// string so vitest/typecheck contexts (which never set DATABASE_URL) don't
// crash at import time on a connection refused error.
if (process.env.DATABASE_URL || process.env.POSTGRES_URL) {
  await runMigrations(db);
}

// Build plugins array - only include Polar if configured
const plugins: BetterAuthPlugin[] = [
  organization({
    // A user's first login auto-creates a personal organization so every
    // session has an active organization. Paid features are scoped to the
    // active organization, not the user.
    allowUserToCreateOrganization: true,
    organizationLimit: 10,
  }),
];

if (polarClient) {
  const products = polarProducts();
  const polarUse: Parameters<typeof polar>[0]["use"] = [
    checkout({
      products: [
        { productId: products.pro, slug: "Pro" },
        { productId: products.free, slug: "Free" },
      ],
      successUrl: presentString(polarSuccessUrl),
      authenticatedUsersOnly: true,
    }),
    portal(),
  ];

  // Wire webhooks only when the secret is configured. Missing secret ->
  // skip webhook mount so the server still boots; subscription mirror
  // stays at whatever the DB says, and paid features refuse everyone.
  const webhookSecret = presentRedacted(polarWebhookSecret);
  if (webhookSecret) {
    polarUse.push(
      webhooks({
        secret: webhookSecret,
        ...polarSubscriptionCallbacks(),
      }),
    );
  }

  plugins.push(
    polar({
      client: polarClient,
      createCustomerOnSignUp: true,
      enableCustomerPortal: true,
      use: polarUse,
    }) as unknown as BetterAuthPlugin,
  );
}

const corsOriginValue = presentString(corsOrigin);

export const auth = betterAuth({
  baseURL: presentString(betterAuthUrl),
  database: drizzleAdapter(db, {
    provider: "pg",
  }),
  trustedOrigins: corsOriginValue ? [corsOriginValue] : [],
  emailAndPassword: {
    enabled: true,
  },
  advanced: {
    defaultCookieAttributes: {
      sameSite: "none",
      secure: true,
      httpOnly: true,
    },
  },
  plugins,
});

export type Auth = typeof auth;
export type Session = (typeof auth)["$Infer"]["Session"];
