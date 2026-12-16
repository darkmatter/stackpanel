// ==============================================================================
// AWS EC2 Instances Module
// ==============================================================================
import * as Effect from "effect/Effect";
import * as Infra from "@stackpanel/infra";
import { Ec2Instance } from "@stackpanel/infra/resources/ec2-instance";

interface SshConfig {
  user?: string;
  port?: number;
  keyPath?: string | null;
}

interface MachineMeta {
  tags?: string[];
  roles?: string[];
  targetEnv?: string | null;
  arch?: string | null;
  ssh?: SshConfig;
}

interface InstanceInput {
  name: string;
  ami: string;
  instanceType?: string;
  subnetId?: string;
  securityGroupIds?: string[];
  keyName?: string | null;
  iamInstanceProfile?: string | null;
  userData?: string | null;
  rootVolumeSize?: number | null;
  associatePublicIp?: boolean;
  tags?: Record<string, string>;
  machine?: MachineMeta;
}

interface AwsEc2Inputs {
  defaults?: InstanceInput;
  instances: InstanceInput[];
}

class AwsEc2InputError extends Error {}

const infra = Infra.make("aws-ec2");

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<AwsEc2Inputs>();
  const defaults = inputs.defaults ?? ({} as InstanceInput);

  const resolved = (inputs.instances ?? []).map(
    (instance): InstanceInput => ({
      ...defaults,
      ...instance,
      tags: { ...(defaults.tags ?? {}), ...(instance.tags ?? {}) },
      machine: {
        ...(defaults.machine ?? {}),
        ...(instance.machine ?? {}),
        ssh: { ...(defaults.machine?.ssh ?? {}), ...(instance.machine?.ssh ?? {}) },
      },
    }),
  );

  const instances = yield* Effect.forEach(resolved, (instance) => {
    if (!instance.subnetId) {
      return Effect.die(new AwsEc2InputError(`EC2 instance "${instance.name}" is missing required subnetId`));
    }
    return Ec2Instance(infra.id(instance.name), {
      name: instance.name,
      ami: instance.ami,
      instanceType: instance.instanceType ?? "t3.micro",
      subnetId: instance.subnetId,
      securityGroupIds: instance.securityGroupIds ?? [],
      keyName: instance.keyName ?? undefined,
      iamInstanceProfile: instance.iamInstanceProfile ?? undefined,
      userData: instance.userData ?? undefined,
      rootVolumeSize: instance.rootVolumeSize ?? undefined,
      associatePublicIp: instance.associatePublicIp ?? true,
      tags: instance.tags ?? {},
    });
  });

  const machines = Object.fromEntries(
    resolved.map((instance, index) => {
      const resource = instances[index]!;
      return [
        instance.name,
        {
          id: resource.instanceId,
          name: instance.name,
          host: [resource.publicDns, resource.publicIp, resource.privateIp],
          ssh: {
            user: instance.machine?.ssh?.user ?? "root",
            port: instance.machine?.ssh?.port ?? 22,
            keyPath: instance.machine?.ssh?.keyPath ?? null,
          },
          tags: instance.machine?.tags ?? [],
          roles: instance.machine?.roles ?? [],
          targetEnv: instance.machine?.targetEnv ?? null,
          arch: instance.machine?.arch ?? null,
          provider: "aws-ec2",
          publicIp: resource.publicIp,
          privateIp: resource.privateIp,
          labels: instance.tags ?? {},
          metadata: {
            instanceType: instance.instanceType ?? "t3.micro",
            subnetId: instance.subnetId ?? null,
          },
        },
      ];
    }),
  );

  return {
    instanceIds: Infra.json(instances.map((instance) => instance.instanceId)),
    publicIps: Infra.json(instances.map((instance) => instance.publicIp), (ips: string[]) => ips.filter(Boolean)),
    privateIps: Infra.json(instances.map((instance) => instance.privateIp), (ips: string[]) => ips.filter(Boolean)),
    publicDns: Infra.json(instances.map((instance) => instance.publicDns), (names: string[]) => names.filter(Boolean)),
    machines: Infra.machinesJson(machines),
  };
});
