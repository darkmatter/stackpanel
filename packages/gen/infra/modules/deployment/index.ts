// ==============================================================================
// Deployment Infra Module — Orchestrator
//
// Reads the Nix-generated infra-inputs.json, builds a deployment plan for
// each app, and declares the app's resources for its host (Cloudflare or
// AWS EC2). Set STACKPANEL_DEPLOYMENT_APP to deploy a single app.
//
// Flow:
//   infra-inputs.json -> plan.ts (build plan) -> deploy{Cloudflare,Aws}App
//     -> Cloudflare: Website.Vite / Website.Nextjs / Worker / etc.
//     -> AWS:        aws-ec2-deploy.ts (VPC + IAM + EC2 + SSM)
// ==============================================================================
import * as Cloudflare from "@alchemy.run/cloudflare";
import * as Alchemy from "alchemy";
import * as Config from "effect/Config";
import * as Data from "effect/Data";
import * as Effect from "effect/Effect";
import * as Option from "effect/Option";
import * as Redacted from "effect/Redacted";
import * as Infra from "@stackpanel/infra";
import { Ec2Server, type EnvironmentValue } from "./aws-ec2-deploy";
import { type AppInput, buildDeploymentPlan, type DeploymentInputs } from "./plan";

class DeploymentError extends Data.TaggedError("DeploymentError")<{ readonly message: string }> {}

const infra = Infra.make("deployment");

// ---- Binding resolution (env vars + secrets) --------------------------------

const STAGE_URL_DEFAULTS: Record<string, (stage: string) => string> = {
  CORS_ORIGIN: (stage) => (stage === "prod" ? "https://stackpanel.com" : `https://${stage}.stackpanel.com`),
  BETTER_AUTH_URL: (stage) => (stage === "prod" ? "https://stackpanel.com" : `https://${stage}.stackpanel.com`),
  POLAR_SUCCESS_URL: (stage) => (stage === "prod" ? "https://stackpanel.com" : `https://${stage}.stackpanel.com`),
};

/**
 * Bindings come from the deploy environment, with stage-derived defaults
 * for app URLs. Secret bindings are passed as Redacted values.
 */
const resolveBindings = (app: AppInput, stage: string, required: boolean) =>
  Effect.gen(function* () {
    const secretSet = new Set(app.secrets);
    const resolved: Record<string, EnvironmentValue> = {};
    for (const key of app.bindings) {
      const fromEnv = yield* Config.option(Config.String(key));
      const fallback = STAGE_URL_DEFAULTS[key]?.(stage);
      const value = Option.getOrUndefined(fromEnv) ?? fallback ?? "";
      if (!secretSet.has(key)) {
        resolved[key] = value;
        continue;
      }
      if (required && !value && stage === "prod") {
        return yield* new DeploymentError({ message: `Missing required secret binding "${key}" for ${app.host} deployment` });
      }
      resolved[key] = Redacted.make(value || "PLACEHOLDER");
    }
    return resolved;
  });

const resolveArtifactLocation = (inputs: DeploymentInputs, stage: string) =>
  Effect.gen(function* () {
    const artifactVersion = Option.getOrUndefined(yield* Config.option(Config.String("EC2_ARTIFACT_VERSION")));
    const artifactBucket =
      Option.getOrUndefined(yield* Config.option(Config.String("EC2_ARTIFACT_BUCKET"))) ??
      inputs.aws?.artifact?.bucket ??
      undefined;
    const artifactKey =
      Option.getOrUndefined(yield* Config.option(Config.String("EC2_ARTIFACT_KEY"))) ??
      (artifactVersion
        ? `${inputs.aws?.artifact?.keyPrefix ?? "web"}/${stage}/${artifactVersion}/release.tar.gz`
        : undefined);

    if (!artifactBucket) {
      return yield* new DeploymentError({
        message: "EC2_ARTIFACT_BUCKET is required unless stackpanel.deployment.aws.artifact.bucket is configured",
      });
    }
    if (!artifactKey) {
      return yield* new DeploymentError({
        message:
          "EC2_ARTIFACT_KEY is required unless EC2_ARTIFACT_VERSION and stackpanel.deployment.aws.artifact.keyPrefix are available",
      });
    }
    return { artifactBucket, artifactKey, artifactVersion };
  });

// ---- Host-specific deploy effects -------------------------------------------

const cloudflareProps = (appName: string, app: AppInput, inputs: DeploymentInputs) => {
  const route = app.cloudflare?.route ?? inputs.cloudflare?.defaultRoute ?? null;
  const compatibilityDate = inputs.cloudflare?.compatibilityDate ?? undefined;
  return {
    name: app.cloudflare?.workerName ?? appName,
    compatibility: {
      ...(compatibilityDate ? { date: compatibilityDate } : {}),
      ...(app.cloudflare?.compatibility === "browser" ? {} : { flags: ["nodejs_compat"] }),
    },
    ...(route ? { routes: [{ pattern: route }] } : {}),
  };
};

const deployCloudflareApp = (appName: string, app: AppInput, inputs: DeploymentInputs, stage: string) =>
  Effect.gen(function* () {
    const env = yield* resolveBindings(app, stage, false);
    const plan = buildDeploymentPlan(appName, app);
    const common = { ...cloudflareProps(appName, app, inputs), env };

    if (plan.kind === "cloudflare-nextjs-app") {
      return yield* Cloudflare.Website.Nextjs(infra.id(`${appName}-${plan.resourceName}`), {
        ...common,
        rootDir: app.path,
        assets: {
          htmlHandling: "auto-trailing-slash",
          notFoundHandling: "none",
          runWorkerFirst: false,
        },
      });
    }
    if (plan.kind !== "cloudflare-app") {
      return yield* new DeploymentError({ message: `Unsupported Cloudflare deployment plan "${plan.kind}" for ${appName}` });
    }

    switch (plan.adapter) {
      case "tanstack-start":
      case "vite":
        // The Vite build's own output directory holds the assets.
        return yield* Cloudflare.Website.Vite(infra.id(plan.resourceName), {
          ...common,
          rootDir: app.path,
        });
      case "astro":
        return yield* Cloudflare.Website.Astro(infra.id(plan.resourceName), {
          ...common,
          rootDir: app.path,
        });
      case "nuxt":
        return yield* Cloudflare.Website.Nuxt(infra.id(plan.resourceName), {
          ...common,
          rootDir: app.path,
        });
      case "worker":
        return yield* Cloudflare.Worker(infra.id(plan.resourceName), {
          ...common,
          main: `${app.path}/${app.entrypoint ?? "src/index.ts"}`,
        });
      default:
        return yield* new DeploymentError({
          message: `Unsupported Cloudflare adapter "${plan.adapter}" for framework "${app.framework}"`,
        });
    }
  });

const deployAwsApp = (appName: string, app: AppInput, inputs: DeploymentInputs, stage: string) =>
  Effect.gen(function* () {
    const environment = yield* resolveBindings(app, stage, true);
    const plan = buildDeploymentPlan(appName, app);
    if (plan.kind !== "aws-ec2-app") {
      return yield* new DeploymentError({ message: `Unsupported AWS deployment plan "${plan.kind}" for ${appName}` });
    }
    const { artifactBucket, artifactKey, artifactVersion } = yield* resolveArtifactLocation(inputs, stage);

    return yield* Ec2Server(infra.id(plan.resourceName), {
      appName,
      artifactBucket,
      artifactKey,
      artifactVersion,
      environment,
      region: app.aws?.region ?? inputs.aws?.region ?? "us-west-2",
      availabilityZone: app.aws?.availabilityZone ?? undefined,
      imageId: app.aws?.imageId ?? undefined,
      instanceType: app.aws?.instanceType ?? inputs.aws?.instanceType ?? undefined,
      keyName: app.aws?.keyName ?? undefined,
      parameterPath: app.aws?.parameterPath ?? `/stackpanel/${stage}/${appName}-runtime`,
      port: app.aws?.port ?? inputs.aws?.port ?? 80,
      httpCidrBlocks: app.aws?.httpCidrBlocks?.length ? app.aws.httpCidrBlocks : undefined,
      sshCidrBlocks: app.aws?.sshCidrBlocks?.length ? app.aws.sshCidrBlocks : undefined,
      rootVolumeSize: app.aws?.rootVolumeSize ?? undefined,
      vpcCidrBlock: app.aws?.vpcCidrBlock ?? undefined,
      subnetCidrBlock: app.aws?.subnetCidrBlock ?? undefined,
      osType: app.aws?.osType ?? "amazon-linux",
      tags: {
        App: "stackpanel",
        Stage: stage,
        ...(app.aws?.tags ?? {}),
      },
    });
  });

// ---- Module -----------------------------------------------------------------

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<DeploymentInputs>();
  const stage = yield* Alchemy.Stage;
  const appFilter = Option.getOrUndefined(yield* Config.option(Config.String("STACKPANEL_DEPLOYMENT_APP")));

  const outputs: Record<string, unknown> = {};
  for (const [appName, app] of Object.entries(inputs.apps ?? {})) {
    if (appFilter !== undefined && appName !== appFilter) continue;
    switch (app.host) {
      case "cloudflare":
        outputs[`${appName}Url`] = (yield* deployCloudflareApp(appName, app, inputs, stage)).url;
        break;
      case "aws":
        outputs[`${appName}Url`] = (yield* deployAwsApp(appName, app, inputs, stage)).url;
        break;
      default:
        return yield* new DeploymentError({ message: `Unsupported host "${app.host}" in infra deployment module` });
    }
  }
  return outputs;
});
