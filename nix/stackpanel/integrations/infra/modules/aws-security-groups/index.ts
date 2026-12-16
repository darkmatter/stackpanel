// ==============================================================================
// AWS Security Groups Module
// ==============================================================================
import * as AWS from "@alchemy.run/aws";
import * as Effect from "effect/Effect";
import * as Infra from "@stackpanel/infra";
import { type RuleConfig, toSecurityGroupRules } from "@stackpanel/infra/aws";

interface SecurityGroupInput {
  name: string;
  description?: string | null;
  ingress?: RuleConfig[];
  egress?: RuleConfig[];
  tags?: Record<string, string>;
}

interface AwsSecurityGroupsInputs {
  vpcId: string;
  groups: SecurityGroupInput[];
}

const infra = Infra.make("aws-security-groups");

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<AwsSecurityGroupsInputs>();

  const groups = yield* Effect.forEach(inputs.groups ?? [], (group) =>
    AWS.EC2.SecurityGroup(infra.id(group.name), {
      groupName: group.name,
      description: group.description ?? group.name,
      vpcId: inputs.vpcId as AWS.EC2.VpcId,
      ingress: toSecurityGroupRules(group.ingress ?? []),
      egress: toSecurityGroupRules(
        (group.egress ?? []).map((rule) => ({
          ...rule,
          protocol: rule.protocol ?? "-1",
          cidrBlocks: rule.cidrBlocks ?? ["0.0.0.0/0"],
          ipv6CidrBlocks: rule.ipv6CidrBlocks ?? ["::/0"],
        })),
      ),
      tags: group.tags,
    }),
  );

  return {
    groupIds: Infra.json(
      Object.fromEntries((inputs.groups ?? []).map((group, index) => [group.name, groups[index]!.groupId])),
    ),
  };
});
