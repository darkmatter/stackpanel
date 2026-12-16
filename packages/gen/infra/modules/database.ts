// ==============================================================================
// Database Infrastructure Module
//
// Provisions the appropriate database backend based on environment:
//   - Neon Postgres (production / CI)
//   - Docker Postgres (local development fallback)
//
// Inputs (from Nix via infra-inputs.json):
//   projectName: string
//   name: string (database name)
//   provider: "auto" | "neon" | "docker"
//   neon: { region, pgVersion, apiKeySsmPath, enableBranching }
//   docker: { image, tag, user, password, port, network }
//   ssm: { enable, pathPrefix }
//
// Neon uses Alchemy's Neon credentials (NEON_API_KEY or an `alchemy login`
// profile). When NEON_API_KEY is unset and `apiKeySsmPath` is configured,
// the key is read from that SSM parameter.
//
// Outputs:
//   { databaseUrl: string, provider: string }
// ==============================================================================
import * as AWS from "@alchemy.run/aws";
import * as Docker from "@alchemy.run/docker";
import * as Neon from "@alchemy.run/neon";
import * as Alchemy from "alchemy";
import * as Config from "effect/Config";
import * as Effect from "effect/Effect";
import * as Option from "effect/Option";
import * as Redacted from "effect/Redacted";
import * as Infra from "@stackpanel/infra";
import { parameter } from "@stackpanel/infra/aws";

interface DatabaseInputs {
  projectName: string;
  name: string;
  provider: "auto" | "neon" | "docker";
  neon: {
    region: string;
    pgVersion: number;
    apiKeySsmPath?: string | null;
    enableBranching?: boolean;
  };
  docker: {
    image: string;
    tag: string;
    user: string;
    password: string;
    port: number;
    network: string;
  };
  ssm: { enable: boolean; pathPrefix: string };
}

const infra = Infra.make("database");

const NON_PREVIEW_STAGES = new Set(["prod", "production", "dev"]);

/** Make the Neon API key in SSM available to the Neon provider. */
const neonApiKeyFromSsm = (ssmPath: string | null | undefined) =>
  Effect.gen(function* () {
    const fromEnv = yield* Config.option(Config.String("NEON_API_KEY"));
    if (Option.isSome(fromEnv) || !ssmPath) return;
    const apiKey = yield* parameter(ssmPath);
    yield* Effect.sync(() => {
      process.env.NEON_API_KEY = apiKey;
    });
  });

const provisionDocker = (inputs: DatabaseInputs) =>
  Effect.gen(function* () {
    const network = yield* Docker.Network(infra.id("network"), {
      name: inputs.docker.network,
    });
    const volume = yield* Docker.Volume(infra.id("postgres-data"), {
      name: `${inputs.name}_postgres_data`,
      labels: { app: inputs.projectName, service: "postgres" },
    });
    const image = yield* Docker.RemoteImage(infra.id("postgres-image"), {
      name: inputs.docker.image,
      tag: inputs.docker.tag,
    });
    yield* Docker.Container(infra.id("postgres-container"), {
      name: `${inputs.projectName}-postgres`,
      image: { imageRef: image.imageRef },
      networks: [{ name: network.name }],
      volumes: [{ hostPath: volume.name, containerPath: "/var/lib/postgresql/data" }],
      environment: {
        POSTGRES_USER: inputs.docker.user,
        POSTGRES_PASSWORD: Redacted.make(inputs.docker.password),
        POSTGRES_DB: inputs.name,
      },
      ports: [{ internal: 5432, external: inputs.docker.port }],
      start: true,
    });
    return `postgresql://${inputs.docker.user}:${inputs.docker.password}@localhost:${inputs.docker.port}/${inputs.name}`;
  });

const provisionNeon = (inputs: DatabaseInputs, stage: string) =>
  Effect.gen(function* () {
    yield* neonApiKeyFromSsm(inputs.neon.apiKeySsmPath);

    const project = yield* Neon.Project(infra.id("neon-project"), {
      name: inputs.name,
      region: inputs.neon.region as Neon.NeonRegion,
      pgVersion: inputs.neon.pgVersion as Neon.NeonPgVersion,
    });

    // Preview stages get their own branch when branching is enabled.
    const connectionUri =
      !NON_PREVIEW_STAGES.has(stage) && inputs.neon.enableBranching
        ? (yield* Neon.Branch(infra.id(`neon-branch-${stage}`), {
            project,
            name: stage,
            endpoints: [{ type: "read_write" }],
          })).connectionUri
        : project.connectionUri;

    if (inputs.ssm.enable) {
      yield* AWS.SSM.Parameter(infra.id("database-url-ssm"), {
        name: `${inputs.ssm.pathPrefix}/${stage}/database-url`,
        type: "SecureString",
        value: connectionUri,
        description: `Database connection URL for ${inputs.projectName} ${stage}`,
        tags: { app: inputs.projectName, stage },
      });
    }
    return connectionUri;
  });

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<DatabaseInputs>();
  const stage = yield* Alchemy.Stage;
  const useDocker = (yield* Config.String("USE_DOCKER").pipe(Config.withDefault("false"))) === "true";
  const provider = inputs.provider === "auto" ? (useDocker ? "docker" : "neon") : inputs.provider;

  const databaseUrl = provider === "docker" ? yield* provisionDocker(inputs) : yield* provisionNeon(inputs, stage);

  return {
    databaseUrl,
    provider,
  };
});
