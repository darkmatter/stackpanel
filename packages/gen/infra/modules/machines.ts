// ==============================================================================
// Machine Inventory Infra Module
//
// Accepts machine definitions from Nix, or reads them from EC2 while the
// stack is planned, and emits a JSON string output.
// This output is intended to be pulled into stackpanel.infra.outputs.machines
// and consumed by Colmena.
// ==============================================================================
import * as ec2 from "@distilled.cloud/aws/ec2";
import * as Effect from "effect/Effect";
import * as Infra from "@stackpanel/infra";

interface MachineSshConfig {
  user?: string;
  port?: number;
  keyPath?: string | null;
}

interface MachineDefinition {
  id?: string | null;
  name?: string | null;
  host?: string | null;
  ssh?: MachineSshConfig;
  tags?: string[];
  roles?: string[];
  provider?: string | null;
  arch?: string | null;
  publicIp?: string | null;
  privateIp?: string | null;
  labels?: Record<string, string>;
  nixosProfile?: string | null;
  nixosModules?: string[];
  targetEnv?: string | null;
  env?: Record<string, string>;
  metadata?: Record<string, unknown>;
}

interface MachineInputs {
  source?: "static" | "aws-ec2";
  machines: Record<string, MachineDefinition>;
  aws?: {
    region?: string | null;
    instanceIds?: string[];
    filters?: Array<{ name: string; values: string[] }>;
    nameTagKeys?: string[];
    roleTagKeys?: string[];
    tagKeys?: string[];
    envTagKeys?: string[];
    hostPreference?: Array<"publicDns" | "publicIp" | "privateIp">;
    ssh?: MachineSshConfig;
  };
}

const infra = Infra.make("machines");

function tagMap(tags?: Array<{ Key?: string; Value?: string }>): Record<string, string> {
  const result: Record<string, string> = {};
  for (const tag of tags ?? []) {
    if (!tag.Key) continue;
    result[tag.Key] = tag.Value ?? "";
  }
  return result;
}

function pickTagValue(tags: Record<string, string>, keys: string[]): string | null {
  for (const key of keys) {
    const value = tags[key];
    if (value) return value;
  }
  return null;
}

function collectTagValues(tags: Record<string, string>, keys: string[]): string[] {
  const values: string[] = [];
  for (const key of keys) {
    const value = tags[key];
    if (value) values.push(value);
  }
  return values;
}

function pickHost(
  instance: {
    PublicDnsName?: string;
    PublicIpAddress?: string;
    PrivateIpAddress?: string;
  },
  preference: Array<"publicDns" | "publicIp" | "privateIp">,
): string | null {
  for (const pref of preference) {
    if (pref === "publicDns" && instance.PublicDnsName) return instance.PublicDnsName;
    if (pref === "publicIp" && instance.PublicIpAddress) return instance.PublicIpAddress;
    if (pref === "privateIp" && instance.PrivateIpAddress) return instance.PrivateIpAddress;
  }
  return null;
}

function mapArchitecture(arch?: string | null): string | null {
  if (!arch) return null;
  if (arch === "arm64") return "aarch64-linux";
  if (arch === "x86_64") return "x86_64-linux";
  return null;
}

const loadAwsMachines = (awsConfig?: MachineInputs["aws"]) =>
  Effect.gen(function* () {
    const config = awsConfig ?? {};
    const instanceIds = config.instanceIds ?? [];
    const filters = (config.filters ?? []).map((filter) => ({
      Name: filter.name,
      Values: filter.values,
    }));

    if (instanceIds.length === 0 && filters.length === 0) {
      yield* Effect.logWarning("[machines] No instance IDs or filters provided; inventory will be empty.");
      return {} as Record<string, MachineDefinition>;
    }

    const hostPreference = config.hostPreference ?? ["publicDns", "publicIp", "privateIp"];
    const nameTagKeys = config.nameTagKeys ?? ["Name"];
    const roleTagKeys = config.roleTagKeys ?? [];
    const tagKeys = config.tagKeys ?? [];
    const envTagKeys = config.envTagKeys ?? [];
    const defaultSsh = config.ssh ?? { user: "root", port: 22, keyPath: null };

    const inventory: Record<string, MachineDefinition> = {};
    let nextToken: string | undefined;

    do {
      const response = yield* ec2.describeInstances({
        InstanceIds: instanceIds.length > 0 ? instanceIds : undefined,
        Filters: filters.length > 0 ? filters : undefined,
        NextToken: nextToken,
        ...(config.region ? { region: config.region } : {}),
      });

      for (const reservation of response.Reservations ?? []) {
        for (const instance of reservation.Instances ?? []) {
          const instanceId = instance.InstanceId ?? "";
          if (!instanceId) continue;

          const tags = tagMap(instance.Tags);
          const name = pickTagValue(tags, nameTagKeys) ?? instanceId;
          const roles = collectTagValues(tags, roleTagKeys);
          const extraTags = collectTagValues(tags, tagKeys);
          const targetEnv = pickTagValue(tags, envTagKeys);
          const host = pickHost(instance, hostPreference);

          inventory[instanceId] = {
            id: instanceId,
            name,
            host,
            ssh: defaultSsh,
            roles,
            tags: extraTags,
            provider: "aws-ec2",
            arch: mapArchitecture(instance.Architecture),
            publicIp: instance.PublicIpAddress ?? null,
            privateIp: instance.PrivateIpAddress ?? null,
            labels: tags,
            targetEnv,
            metadata: {
              availabilityZone: instance.Placement?.AvailabilityZone,
              instanceType: instance.InstanceType,
              state: instance.State?.Name,
            },
          };
        }
      }

      nextToken = response.NextToken;
    } while (nextToken);

    return inventory;
  });

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<MachineInputs>();
  const source = inputs.source ?? "static";
  const machines = source === "aws-ec2" ? yield* loadAwsMachines(inputs.aws) : (inputs.machines ?? {});
  return {
    machines: JSON.stringify(machines),
  };
});
