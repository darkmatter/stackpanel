// ==============================================================================
// AWS EC2 Apps Module
//
// High-level app-centric EC2 provisioning with optional:
//   - Security group creation
//   - Key pair import
//   - IAM role + instance profile
//   - ALB + target group + listeners + host-based routing
//   - ECR repository + GitHub OIDC push role
//   - SSM parameter wiring (env file generation)
//   - Machine inventory for Colmena
//
// AMIs and the default network are looked up while the stack is planned.
// ==============================================================================
import * as AWS from "@alchemy.run/aws";
import type { Input } from "alchemy";
import type { PolicyDocument } from "@alchemy.run/aws/IAM/Policy";
import * as Effect from "effect/Effect";
import * as Infra from "@stackpanel/infra";
import {
  defaultNetwork,
  environment,
  nixosImage,
  type RuleConfig,
  toSecurityGroupRules,
  ubuntuImage,
} from "@stackpanel/infra/aws";
import { Ec2Instance } from "@stackpanel/infra/resources/ec2-instance";

type ListenerArn = AWS.ELBv2.Listener["Attributes"]["listenerArn"];

// =============================================================================
// Types
// =============================================================================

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

interface SecurityGroupConfig {
  create?: boolean;
  name?: string | null;
  description?: string | null;
  ingress?: RuleConfig[];
  egress?: RuleConfig[];
  tags?: Record<string, string>;
}

interface KeyPairConfig {
  create?: boolean;
  name?: string | null;
  publicKey?: string | null;
  tags?: Record<string, string>;
  destroyOnDelete?: boolean;
}

interface InlinePolicy {
  name: string;
  document: PolicyDocument;
}

interface IamConfig {
  enable?: boolean;
  roleName?: string | null;
  assumeRolePolicy?: PolicyDocument | null;
  managedPolicyArns?: string[];
  inlinePolicies?: InlinePolicy[];
  tags?: Record<string, string>;
  instanceProfileName?: string | null;
  instanceProfileTags?: Record<string, string>;
}

interface NixosConfig {
  amiId?: string | null;
  flakeUrl?: string | null;
  hostConfig?: string | null;
  flakeVersion?: string;
}

interface AlbHealthCheck {
  enabled?: boolean;
  path?: string;
  protocol?: "HTTP" | "HTTPS" | "TCP";
  port?: string | null;
  interval?: number;
  timeout?: number;
  healthyThreshold?: number;
  unhealthyThreshold?: number;
  matcher?: string;
}

interface AlbTargetGroupConfig {
  port?: number;
  protocol?: "HTTP" | "HTTPS" | "TCP";
  healthCheck?: AlbHealthCheck;
}

interface AlbConfig {
  enable?: boolean;
  create?: boolean;
  name?: string | null;
  scheme?: "internet-facing" | "internal";
  ipAddressType?: "ipv4" | "dualstack";
  subnetIds?: string[];
  securityGroupIds?: string[];
  http?: boolean;
  https?: boolean;
  certificateArn?: string | null;
  sslPolicy?: string;
  existingListenerHttpArn?: string | null;
  existingListenerHttpsArn?: string | null;
  hostnames?: string[];
  hostRulePriority?: number;
  targetGroup?: AlbTargetGroupConfig;
}

interface GithubOidcConfig {
  enable?: boolean;
  repoOwner?: string | null;
  repoName?: string | null;
  allowedBranches?: string[];
  allowedWorkflows?: string[];
  allowTags?: boolean;
  roleName?: string | null;
  oidcProviderArn?: string | null;
  createOidcProvider?: boolean;
}

interface EcrConfig {
  enable?: boolean;
  create?: boolean;
  repoName?: string | null;
  imageTagMutability?: "MUTABLE" | "IMMUTABLE";
  scanOnPush?: boolean;
  lifecyclePolicy?: string | null;
  github?: GithubOidcConfig;
}

interface SsmConfig {
  enable?: boolean;
  region?: string | null;
  pathPrefix?: string | null;
  parameters?: Record<string, string>;
  secureParameters?: Record<string, string>;
  envFilePath?: string | null;
  refreshScriptPath?: string | null;
  installCli?: boolean;
  useChamber?: boolean;
}

interface InstanceOverride {
  name?: string | null;
  ami?: string | null;
  osType?: "ubuntu" | "nixos";
  nixos?: NixosConfig;
  instanceType?: string | null;
  subnetId?: string | null;
  securityGroupIds?: string[];
  keyName?: string | null;
  iamInstanceProfile?: string | null;
  userData?: string | null;
  rootVolumeSize?: number | null;
  associatePublicIp?: boolean;
  tags?: Record<string, string>;
  machine?: MachineMeta;
}

interface AppConfig {
  instanceCount?: number;
  instances?: InstanceOverride[];
  ami?: string | null;
  osType?: "ubuntu" | "nixos";
  nixos?: NixosConfig;
  instanceType?: string | null;
  vpcId?: string | null;
  subnetIds?: string[];
  securityGroupIds?: string[];
  securityGroup?: SecurityGroupConfig;
  keyName?: string | null;
  keyPair?: KeyPairConfig;
  iam?: IamConfig;
  iamInstanceProfile?: string | null;
  userData?: string | null;
  rootVolumeSize?: number | null;
  associatePublicIp?: boolean;
  tags?: Record<string, string>;
  alb?: AlbConfig;
  ecr?: EcrConfig;
  ssm?: SsmConfig;
  machine?: MachineMeta;
}

interface AwsEc2AppInputs {
  defaults?: AppConfig;
  apps: Record<string, AppConfig>;
}

// =============================================================================
// Helpers
// =============================================================================

const infra = Infra.make("aws-ec2-app");

function pickList<T>(...lists: Array<T[] | undefined | null>): T[] {
  for (const list of lists) {
    if (list && list.length > 0) return list;
  }
  return [];
}

function mergeTags(...sources: Array<Record<string, string> | undefined>): Record<string, string> {
  const merged: Record<string, string> = {};
  for (const source of sources) {
    if (!source) continue;
    Object.assign(merged, source);
  }
  return merged;
}

function mergeMachineMeta(...sources: Array<MachineMeta | undefined>): MachineMeta {
  const result: MachineMeta = {};
  const tags = new Set<string>();
  const roles = new Set<string>();

  for (const source of sources) {
    if (!source) continue;
    (source.tags ?? []).forEach((tag) => tags.add(tag));
    (source.roles ?? []).forEach((role) => roles.add(role));
    if (source.targetEnv) result.targetEnv = source.targetEnv;
    if (source.arch) result.arch = source.arch;
    if (source.ssh) {
      result.ssh = {
        ...(result.ssh ?? {}),
        ...source.ssh,
      };
    }
  }

  if (tags.size > 0) result.tags = Array.from(tags);
  if (roles.size > 0) result.roles = Array.from(roles);
  return result;
}

function sanitizeAwsName(name: string, maxLength = 32) {
  return name.replace(/[^a-zA-Z0-9-]/g, "-").slice(0, maxLength);
}

const resolveAmi = (explicitAmi: string | null | undefined, osType: "ubuntu" | "nixos", nixos?: NixosConfig) => {
  if (explicitAmi) return Effect.succeed(explicitAmi);
  if (osType === "nixos") return nixos?.amiId ? Effect.succeed(nixos.amiId) : nixosImage();
  return ubuntuImage;
};

function buildNixosUserData(nixos?: NixosConfig): string | null {
  if (!nixos?.flakeUrl || !nixos?.hostConfig) return null;
  const flakeVersion = nixos.flakeVersion ?? "*";
  return `#!/usr/bin/env bash
set -euo pipefail
exec >> /var/log/user-data.log 2>&1

echo "[+] Authenticating with FlakeHub using AWS STS..."
determinate-nixd login aws

echo "[+] Applying NixOS configuration: ${nixos.flakeUrl}/${flakeVersion}#nixosConfigurations.${nixos.hostConfig}"
fh apply nixos "${nixos.flakeUrl}/${flakeVersion}#nixosConfigurations.${nixos.hostConfig}"

echo "[+] NixOS configuration applied successfully"
`;
}

const ALL_TRAFFIC: RuleConfig[] = [
  { fromPort: 0, toPort: 0, protocol: "-1", cidrBlocks: ["0.0.0.0/0"], ipv6CidrBlocks: ["::/0"] },
];

const EC2_ASSUME_ROLE_POLICY: PolicyDocument = {
  Version: "2012-10-17",
  Statement: [
    {
      Effect: "Allow",
      Principal: { Service: "ec2.amazonaws.com" },
      Action: ["sts:AssumeRole"],
    },
  ],
};

const DEFAULT_ECR_LIFECYCLE_POLICY = JSON.stringify({
  rules: [
    {
      rulePriority: 1,
      description: "Keep last 50 images",
      selection: {
        tagStatus: "any",
        countType: "imageCountMoreThan",
        countNumber: 50,
      },
      action: { type: "expire" },
    },
  ],
});

// =============================================================================
// Per-app provisioning
// =============================================================================

interface AppContext {
  readonly accountId: string;
  readonly region: string;
  readonly defaultNetwork: { vpcId: string; subnetIds: string[] };
  readonly defaults: AppConfig;
}

const provisionApp = (appName: string, appConfig: AppConfig, ctx: AppContext) =>
  Effect.gen(function* () {
    const { defaults } = ctx;
    const appSecurityGroup = { ...defaults.securityGroup, ...appConfig.securityGroup };
    const appKeyPair = { ...defaults.keyPair, ...appConfig.keyPair };
    const appIam = { ...defaults.iam, ...appConfig.iam };
    const appAlb = { ...defaults.alb, ...appConfig.alb };
    const appEcr = { ...defaults.ecr, ...appConfig.ecr };
    const appSsm = { ...defaults.ssm, ...appConfig.ssm };

    const vpcId = appConfig.vpcId ?? defaults.vpcId ?? ctx.defaultNetwork.vpcId;
    const subnetIds = pickList(appConfig.subnetIds, defaults.subnetIds, ctx.defaultNetwork.subnetIds);
    if (subnetIds.length === 0) {
      return yield* Effect.die(new Error(`aws-ec2-app: no subnet IDs available for ${appName}`));
    }
    const appTags = mergeTags(defaults.tags, appConfig.tags);

    // -------------------------------------------------------------------------
    // Security group
    // -------------------------------------------------------------------------
    let securityGroupIds: Array<string | AWS.EC2.SecurityGroup["Attributes"]["groupId"]> = pickList(
      appConfig.securityGroupIds,
      defaults.securityGroupIds,
    );
    let securityGroupRef: { groupId: Input<string> } | undefined;
    if (appSecurityGroup?.create) {
      const sgName = appSecurityGroup.name ?? `${appName}-sg`;
      const egressRules = (appSecurityGroup.egress ?? []).length > 0 ? appSecurityGroup.egress! : ALL_TRAFFIC;
      securityGroupRef = yield* AWS.EC2.SecurityGroup(infra.id(`${appName}-sg`), {
        groupName: sgName,
        description: appSecurityGroup.description ?? sgName,
        vpcId: vpcId as AWS.EC2.VpcId,
        ingress: toSecurityGroupRules(appSecurityGroup.ingress ?? []),
        egress: toSecurityGroupRules(egressRules),
        tags: mergeTags(appTags, appSecurityGroup.tags),
      });
    }

    // -------------------------------------------------------------------------
    // Key pair
    // -------------------------------------------------------------------------
    let keyName: Input<string> | null = appConfig.keyName ?? defaults.keyName ?? null;
    if (appKeyPair?.create) {
      if (!appKeyPair.name || !appKeyPair.publicKey) {
        return yield* Effect.die(new Error(`aws-ec2-app: key pair name and public key required for ${appName}`));
      }
      const keyPair = yield* AWS.EC2.KeyPair(infra.id(`${appName}-key`), {
        keyName: appKeyPair.name,
        publicKeyMaterial: appKeyPair.publicKey,
        tags: appKeyPair.tags,
      });
      keyName = keyPair.keyName;
    }

    // -------------------------------------------------------------------------
    // IAM role + instance profile
    // -------------------------------------------------------------------------
    let iamInstanceProfile: Input<string> | null = appConfig.iamInstanceProfile ?? defaults.iamInstanceProfile ?? null;
    if (appIam?.enable) {
      const roleName = appIam.roleName ?? `${appName}-role`;
      const role = yield* AWS.IAM.Role(infra.id(`${appName}-role`), {
        roleName,
        assumeRolePolicyDocument: appIam.assumeRolePolicy ?? EC2_ASSUME_ROLE_POLICY,
        description: `EC2 role for ${appName}`,
        managedPolicyArns: appIam.managedPolicyArns ?? [],
        inlinePolicies: Object.fromEntries(
          (appIam.inlinePolicies ?? []).map((policy) => [policy.name, policy.document]),
        ),
        tags: appIam.tags,
      });
      const profile = yield* AWS.IAM.InstanceProfile(infra.id(`${appName}-profile`), {
        instanceProfileName: appIam.instanceProfileName ?? `${roleName}-profile`,
        roleName: role.roleName,
        tags: appIam.tags,
      });
      iamInstanceProfile = profile.instanceProfileName;
    }

    // -------------------------------------------------------------------------
    // SSM parameters
    // -------------------------------------------------------------------------
    let ssmOutput: Record<string, unknown> | undefined;
    if (appSsm?.enable) {
      const prefix = appSsm.pathPrefix ?? `/${appName}`;
      const allParams = {
        ...(appSsm.parameters ?? {}),
        ...(appSsm.secureParameters ?? {}),
      };
      const secureKeys = new Set(Object.keys(appSsm.secureParameters ?? {}));

      yield* Effect.forEach(
        Object.entries(allParams),
        ([key, value]) =>
          AWS.SSM.Parameter(infra.id(`${appName}-ssm-${key.toLowerCase()}`), {
            name: `${prefix}/${key}`,
            value,
            type: secureKeys.has(key) ? "SecureString" : "String",
          }),
        { discard: true },
      );

      ssmOutput = {
        pathPrefix: prefix,
        parameterCount: Object.keys(allParams).length,
        envFilePath: appSsm.envFilePath ?? `/etc/default/${appName}.env`,
      };
    }

    // -------------------------------------------------------------------------
    // ECR repository + GitHub OIDC push role
    // -------------------------------------------------------------------------
    let ecrOutput: Record<string, unknown> | undefined;
    if (appEcr?.enable) {
      const repoName = appEcr.repoName ?? appName;
      if (appEcr.create !== false) {
        const repo = yield* AWS.ECR.Repository(infra.id(`${appName}-ecr`), {
          repositoryName: repoName,
          imageTagMutability: appEcr.imageTagMutability,
          scanOnPush: appEcr.scanOnPush ?? true,
          lifecyclePolicyText: appEcr.lifecyclePolicy ?? DEFAULT_ECR_LIFECYCLE_POLICY,
          tags: appTags,
        });
        ecrOutput = {
          repositoryUrl: repo.repositoryUri,
          repositoryArn: repo.repositoryArn,
          repositoryName: repo.repositoryName,
        };
      }

      const github = appEcr.github;
      if (github?.enable) {
        let oidcProviderArn: Input<string> | null = github.oidcProviderArn ?? null;
        if (!oidcProviderArn && github.createOidcProvider) {
          const oidc = yield* AWS.IAM.OpenIDConnectProvider(infra.id(`${appName}-oidc`), {
            url: "https://token.actions.githubusercontent.com",
            clientIDList: ["sts.amazonaws.com"],
          });
          oidcProviderArn = oidc.openIDConnectProviderArn;
        }

        if (oidcProviderArn && github.repoOwner && github.repoName) {
          const repoRef = `repo:${github.repoOwner}/${github.repoName}`;
          const allSubjects = [
            ...(github.allowedBranches ?? []).map((branch) => `${repoRef}:ref:refs/heads/${branch}`),
            ...(github.allowTags ? [`${repoRef}:ref:refs/tags/*`] : []),
            ...(github.allowedWorkflows ?? []).map((workflow) => `${repoRef}:workflow:${workflow}`),
          ];
          if (allSubjects.length === 0) allSubjects.push(`${repoRef}:*`);

          const ghaRoleName = github.roleName ?? `${appName}-gha-ecr-push`;
          const ecrRepoArn = `arn:aws:ecr:${ctx.region}:${ctx.accountId}:repository/${repoName}`;
          const ssmPrefix = appSsm?.pathPrefix ?? `/${appName}`;

          yield* AWS.IAM.Role(infra.id(`${appName}-gha-role`), {
            roleName: ghaRoleName,
            assumeRolePolicyDocument: {
              Version: "2012-10-17",
              Statement: [
                {
                  Sid: "GitHubActionsFederatedOIDC",
                  Effect: "Allow",
                  Principal: { Federated: oidcProviderArn },
                  Action: ["sts:AssumeRoleWithWebIdentity"],
                  Condition: {
                    StringLike: {
                      "token.actions.githubusercontent.com:aud": "sts.amazonaws.com",
                      "token.actions.githubusercontent.com:sub": allSubjects,
                    },
                  },
                },
                {
                  Sid: "AllowRoot",
                  Effect: "Allow",
                  Principal: { AWS: `arn:aws:iam::${ctx.accountId}:root` },
                  Action: ["sts:AssumeRole"],
                },
              ],
            },
            description: `GitHub Actions role for ${appName} ECR push`,
            tags: appTags,
            inlinePolicies: {
              [`${ghaRoleName}-ecr`]: {
                Version: "2012-10-17",
                Statement: [
                  { Sid: "ECRAuth", Effect: "Allow", Action: ["ecr:GetAuthorizationToken"], Resource: "*" },
                  {
                    Sid: "ECRPushPull",
                    Effect: "Allow",
                    Action: [
                      "ecr:BatchCheckLayerAvailability",
                      "ecr:BatchGetImage",
                      "ecr:CompleteLayerUpload",
                      "ecr:InitiateLayerUpload",
                      "ecr:PutImage",
                      "ecr:UploadLayerPart",
                      "ecr:DescribeImages",
                      "ecr:GetDownloadUrlForLayer",
                      "ecr:ListImages",
                    ],
                    Resource: [ecrRepoArn],
                  },
                  {
                    Sid: "SSMAccess",
                    Effect: "Allow",
                    Action: [
                      "ssm:GetParameter",
                      "ssm:GetParameters",
                      "ssm:GetParametersByPath",
                      "ssm:PutParameter",
                      "ssm:DeleteParameter",
                      "ssm:DescribeParameters",
                    ],
                    Resource: [`arn:aws:ssm:${ctx.region}:${ctx.accountId}:parameter${ssmPrefix}/*`],
                  },
                  {
                    Sid: "SSMSendCommand",
                    Effect: "Allow",
                    Action: ["ssm:SendCommand", "ssm:ListCommandInvocations", "ssm:GetCommandInvocation"],
                    Resource: [
                      "arn:aws:ssm:*:*:document/AWS-RunShellScript",
                      `arn:aws:ec2:*:${ctx.accountId}:instance/*`,
                    ],
                  },
                  {
                    Sid: "ECRCreateRepo",
                    Effect: "Allow",
                    Action: ["ecr:CreateRepository", "ecr:DescribeRepositories"],
                    Resource: "*",
                  },
                ],
              },
            },
          });

          ecrOutput = { ...(ecrOutput ?? {}), ghaRoleName };
        }
      }
    }

    // -------------------------------------------------------------------------
    // EC2 instances
    // -------------------------------------------------------------------------
    const instanceList =
      (appConfig.instances ?? []).length > 0
        ? (appConfig.instances ?? [])
        : Array.from({ length: appConfig.instanceCount ?? 1 }, () => ({}) as InstanceOverride);

    const machines: Record<string, Record<string, unknown>> = {};
    const instances = yield* Effect.forEach(instanceList, (instance, index) =>
      Effect.gen(function* () {
        const instanceName = instance.name ?? `${appName}-${index + 1}`;
        const osType = instance.osType ?? appConfig.osType ?? defaults.osType ?? "ubuntu";
        const nixosConfig = { ...defaults.nixos, ...appConfig.nixos, ...instance.nixos };
        const ami = yield* resolveAmi(instance.ami ?? appConfig.ami ?? defaults.ami, osType, nixosConfig);
        const subnetId = instance.subnetId ?? subnetIds[index % subnetIds.length]!;
        const userData =
          instance.userData ??
          appConfig.userData ??
          defaults.userData ??
          (osType === "nixos" ? buildNixosUserData(nixosConfig) : null);
        const instanceType = instance.instanceType ?? appConfig.instanceType ?? defaults.instanceType ?? "t3.micro";

        const instanceTags = mergeTags(defaults.tags, appConfig.tags, instance.tags, {
          Name: instanceName,
          Service: appName,
          OSType: osType,
        });
        if (osType === "nixos" && nixosConfig.hostConfig) {
          instanceTags.NixOSHostConfig = nixosConfig.hostConfig;
        }
        if (osType === "nixos" && nixosConfig.flakeUrl) {
          instanceTags.NixOSFlakeURL = nixosConfig.flakeUrl;
        }

        const resource = yield* Ec2Instance(infra.id(instanceName), {
          name: instanceName,
          ami,
          instanceType,
          subnetId,
          securityGroupIds: (instance.securityGroupIds?.length
            ? instance.securityGroupIds
            : securityGroupRef
              ? [securityGroupRef.groupId]
              : securityGroupIds),
          keyName: instance.keyName ?? appConfig.keyName ?? keyName,
          iamInstanceProfile: instance.iamInstanceProfile ?? iamInstanceProfile,
          userData: userData ?? undefined,
          rootVolumeSize: instance.rootVolumeSize ?? appConfig.rootVolumeSize ?? defaults.rootVolumeSize ?? undefined,
          associatePublicIp: instance.associatePublicIp ?? appConfig.associatePublicIp ?? defaults.associatePublicIp ?? true,
          tags: instanceTags,
        });

        const machineMeta = mergeMachineMeta(defaults.machine, appConfig.machine, instance.machine);
        machines[instanceName] = {
          id: resource.instanceId,
          name: instanceName,
          host: [resource.publicDns, resource.publicIp, resource.privateIp],
          ssh: {
            user: machineMeta.ssh?.user ?? "root",
            port: machineMeta.ssh?.port ?? 22,
            keyPath: machineMeta.ssh?.keyPath ?? null,
          },
          tags: machineMeta.tags ?? [],
          roles: machineMeta.roles ?? [],
          targetEnv: machineMeta.targetEnv ?? null,
          arch: machineMeta.arch ?? null,
          provider: "aws-ec2",
          publicIp: resource.publicIp,
          privateIp: resource.privateIp,
          labels: instanceTags,
          metadata: { subnetId, instanceType },
        };
        return { name: instanceName, resource };
      }),
    );

    // -------------------------------------------------------------------------
    // ALB + target group + listeners + host rules
    // -------------------------------------------------------------------------
    let albOutput: Record<string, unknown> | undefined;
    if (appAlb?.enable && instances.length > 0) {
      const tgPort = appAlb.targetGroup?.port ?? 80;
      const tgHealthCheck = appAlb.targetGroup?.healthCheck ?? {};

      const tg = yield* AWS.ELBv2.TargetGroup(infra.id(`${appName}-tg`), {
        name: sanitizeAwsName(`${appName}-tg`),
        port: tgPort,
        protocol: appAlb.targetGroup?.protocol ?? "HTTP",
        vpcId,
        targetType: "instance",
        healthCheckEnabled: tgHealthCheck.enabled ?? true,
        healthCheckProtocol: tgHealthCheck.protocol ?? "HTTP",
        healthCheckPort: tgHealthCheck.port ?? undefined,
        healthCheckPath: tgHealthCheck.path ?? "/",
        healthCheckInterval: `${tgHealthCheck.interval ?? 30} seconds`,
        healthCheckTimeout: `${tgHealthCheck.timeout ?? 10} seconds`,
        healthyThresholdCount: tgHealthCheck.healthyThreshold ?? 2,
        unhealthyThresholdCount: tgHealthCheck.unhealthyThreshold ?? 3,
        matcher: tgHealthCheck.matcher ? { HttpCode: tgHealthCheck.matcher } : undefined,
        tags: appTags,
      });

      yield* Effect.forEach(
        instances,
        ({ name, resource }) =>
          AWS.ELBv2.TargetGroupAttachment(infra.id(`${appName}-tg-${name}`), {
            targetGroupArn: tg.targetGroupArn,
            targetId: resource.instanceId,
            port: tgPort,
          }),
        { discard: true },
      );

      const forward = [{ type: "forward" as const, targetGroups: [{ targetGroupArn: tg.targetGroupArn }] }];
      let httpListenerArn: Input<ListenerArn> | null = null;
      let httpsListenerArn: Input<ListenerArn> | null = null;

      if (appAlb.create !== false) {
        const albSgName = appAlb.name ? `${appAlb.name}-alb-sg` : `${appName}-alb-sg`;
        const albSg = yield* AWS.EC2.SecurityGroup(infra.id(`${appName}-alb-sg`), {
          groupName: albSgName,
          description: `ALB security group for ${appName}`,
          vpcId: vpcId as AWS.EC2.VpcId,
          ingress: toSecurityGroupRules([
            { fromPort: 80, toPort: 80, cidrBlocks: ["0.0.0.0/0"], ipv6CidrBlocks: ["::/0"], description: "HTTP" },
            { fromPort: 443, toPort: 443, cidrBlocks: ["0.0.0.0/0"], ipv6CidrBlocks: ["::/0"], description: "HTTPS" },
          ]),
          egress: toSecurityGroupRules(ALL_TRAFFIC),
          tags: mergeTags(appTags, { Name: albSgName }),
        });

        const alb = yield* AWS.ELBv2.LoadBalancer(infra.id(`${appName}-alb`), {
          name: sanitizeAwsName(appAlb.name ?? `${appName}-alb`),
          subnets: pickList(appAlb.subnetIds, subnetIds) as AWS.EC2.SubnetId[],
          securityGroups: appAlb.securityGroupIds?.length
            ? (appAlb.securityGroupIds as AWS.EC2.SecurityGroupId[])
            : [albSg.groupId],
          scheme: appAlb.scheme ?? "internet-facing",
          ipAddressType: appAlb.ipAddressType ?? "ipv4",
          type: "application",
          tags: appTags,
        });

        if (appAlb.http !== false) {
          const httpListener = yield* AWS.ELBv2.Listener(infra.id(`${appName}-http`), {
            loadBalancerArn: alb.loadBalancerArn,
            port: 80,
            protocol: "HTTP",
            defaultActions: forward,
          });
          httpListenerArn = httpListener.listenerArn;
        }

        if (appAlb.https && appAlb.certificateArn) {
          const httpsListener = yield* AWS.ELBv2.Listener(infra.id(`${appName}-https`), {
            loadBalancerArn: alb.loadBalancerArn,
            port: 443,
            protocol: "HTTPS",
            sslPolicy: appAlb.sslPolicy ?? "ELBSecurityPolicy-TLS13-1-2-2021-06",
            certificateArn: appAlb.certificateArn,
            defaultActions: forward,
          });
          httpsListenerArn = httpsListener.listenerArn;
        }

        albOutput = {
          albArn: alb.loadBalancerArn,
          albDnsName: alb.dnsName,
          albZoneId: alb.canonicalHostedZoneId,
          targetGroupArn: tg.targetGroupArn,
          httpListenerArn,
          httpsListenerArn,
        };
      } else {
        // Use existing shared listeners
        // ARNs from config are trusted as listener ARNs.
        httpListenerArn = (appAlb.existingListenerHttpArn as ListenerArn | undefined) ?? null;
        httpsListenerArn = (appAlb.existingListenerHttpsArn as ListenerArn | undefined) ?? null;
        albOutput = { targetGroupArn: tg.targetGroupArn, httpListenerArn, httpsListenerArn };
      }

      const hostnames = appAlb.hostnames ?? [];
      const listenerArn = httpsListenerArn ?? httpListenerArn;
      if (hostnames.length > 0 && listenerArn) {
        yield* AWS.ELBv2.ListenerRule(infra.id(`${appName}-host-rule`), {
          listenerArn,
          priority: appAlb.hostRulePriority ?? 100,
          conditions: [{ hostHeader: { values: hostnames } }],
          actions: forward,
        });
      }
    }

    return {
      instances,
      machines,
      albOutput,
      ecrOutput,
      ssmOutput,
    };
  });

// =============================================================================
// Module
// =============================================================================

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<AwsEc2AppInputs>();
  const { accountId, region } = yield* environment;
  const network = yield* defaultNetwork;
  const ctx: AppContext = { accountId, region, defaultNetwork: network, defaults: inputs.defaults ?? {} };

  const instanceIds: Record<string, unknown> = {};
  const publicIps: Record<string, unknown> = {};
  const privateIps: Record<string, unknown> = {};
  const publicDns: Record<string, unknown> = {};
  const machines: Record<string, Record<string, unknown>> = {};
  const albOutputs: Record<string, unknown> = {};
  const ecrOutputs: Record<string, unknown> = {};
  const ssmOutputs: Record<string, unknown> = {};

  for (const [appName, appConfig] of Object.entries(inputs.apps ?? {})) {
    const app = yield* provisionApp(appName, appConfig, ctx);
    for (const { name, resource } of app.instances) {
      instanceIds[name] = resource.instanceId;
      publicIps[name] = resource.publicIp;
      privateIps[name] = resource.privateIp;
      publicDns[name] = resource.publicDns;
    }
    Object.assign(machines, app.machines);
    if (app.albOutput) albOutputs[appName] = app.albOutput;
    if (app.ecrOutput) ecrOutputs[appName] = app.ecrOutput;
    if (app.ssmOutput) ssmOutputs[appName] = app.ssmOutput;
  }

  // Instances without a public address are left out, as before.
  const present = (values: Record<string, string | null>) =>
    Object.fromEntries(Object.entries(values).filter(([, value]) => Boolean(value)));

  return {
    instanceIds: Infra.json(instanceIds),
    publicIps: Infra.json(publicIps, present),
    privateIps: Infra.json(privateIps, present),
    publicDns: Infra.json(publicDns, present),
    machines: Infra.machinesJson(machines),
    albOutputs: Infra.json(albOutputs),
    ecrOutputs: Infra.json(ecrOutputs),
    ssmOutputs: Infra.json(ssmOutputs),
  };
});
