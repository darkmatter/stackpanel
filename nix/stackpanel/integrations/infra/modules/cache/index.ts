// ==============================================================================
// Cache Infrastructure Module
//
// Provisions the appropriate cache/Redis backend based on environment:
//   - Upstash Redis (production / CI)
//   - Docker Valkey (local development fallback)
//
// Inputs (from Nix via infra-inputs.json):
//   projectName: string
//   provider: "auto" | "upstash" | "docker"
//   upstash: { region, apiKeySsmPath, emailSsmPath }
//   docker: { image, tag, port, network }
//   ssm: { enable, pathPrefix }
//
// Outputs:
//   { redisUrl: string, redisToken: string, provider: string }
// ==============================================================================
import * as AWS from "@alchemy.run/aws";
import * as Docker from "@alchemy.run/docker";
import * as Alchemy from "alchemy";
import * as Output from "alchemy/Output";
import * as Config from "effect/Config";
import * as Effect from "effect/Effect";
import * as Redacted from "effect/Redacted";
import * as Infra from "@stackpanel/infra";
import { parameter } from "@stackpanel/infra/aws";
import { UpstashRedis } from "@stackpanel/infra/resources/upstash-redis";

interface CacheInputs {
  projectName: string;
  provider: "auto" | "upstash" | "docker";
  upstash: { region: string; apiKeySsmPath: string; emailSsmPath: string };
  docker: { image: string; tag: string; port: number; network: string };
  ssm: { enable: boolean; pathPrefix: string };
}

const infra = Infra.make("cache");

const provisionDocker = (inputs: CacheInputs) =>
  Effect.gen(function* () {
    const network = yield* Docker.Network(infra.id("network"), {
      name: inputs.docker.network,
    });
    const volume = yield* Docker.Volume(infra.id("redis-data"), {
      name: `${inputs.projectName}_redis_data`,
      labels: { app: inputs.projectName, service: "redis" },
    });
    const image = yield* Docker.RemoteImage(infra.id("redis-image"), {
      name: inputs.docker.image,
      tag: inputs.docker.tag,
    });
    yield* Docker.Container(infra.id("redis-container"), {
      name: `${inputs.projectName}-redis`,
      image: { imageRef: image.imageRef },
      networks: [{ name: network.name }],
      volumes: [{ hostPath: volume.name, containerPath: "/data" }],
      ports: [{ internal: 6379, external: inputs.docker.port }],
      start: true,
    });
    return { redisUrl: `redis://localhost:${inputs.docker.port}`, redisToken: "" };
  });

const provisionUpstash = (inputs: CacheInputs, stage: string) =>
  Effect.gen(function* () {
    const apiKey = yield* parameter(inputs.upstash.apiKeySsmPath);
    const email = yield* parameter(inputs.upstash.emailSsmPath);

    const redis = yield* UpstashRedis(infra.id(`redis-${stage}`), {
      name: `${inputs.projectName}-${stage}`,
      primaryRegion: inputs.upstash.region,
      apiKey: Redacted.make(apiKey),
      email,
    });

    if (inputs.ssm.enable) {
      yield* AWS.SSM.Parameter(infra.id("redis-url-ssm"), {
        name: `${inputs.ssm.pathPrefix}/${stage}/redis-url`,
        type: "String",
        value: redis.endpoint,
        description: `Redis URL for ${inputs.projectName} ${stage}`,
        tags: { app: inputs.projectName, stage },
      });
      yield* AWS.SSM.Parameter(infra.id("redis-token-ssm"), {
        name: `${inputs.ssm.pathPrefix}/${stage}/redis-token`,
        type: "SecureString",
        value: redis.restToken,
        description: `Redis REST token for ${inputs.projectName} ${stage}`,
        tags: { app: inputs.projectName, stage },
      });
    }

    return {
      redisUrl: redis.endpoint,
      redisToken: Output.map(redis.restToken, (token) => Redacted.value(token)),
    };
  });

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<CacheInputs>();
  const stage = yield* Alchemy.Stage;
  const useDocker = (yield* Config.String("USE_DOCKER").pipe(Config.withDefault("false"))) === "true";
  const provider = inputs.provider === "auto" ? (useDocker ? "docker" : "upstash") : inputs.provider;

  const { redisUrl, redisToken } =
    provider === "docker" ? yield* provisionDocker(inputs) : yield* provisionUpstash(inputs, stage);

  return {
    redisUrl,
    redisToken,
    provider,
  };
});
