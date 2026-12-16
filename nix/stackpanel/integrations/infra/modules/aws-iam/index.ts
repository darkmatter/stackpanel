// ==============================================================================
// AWS IAM Role + Instance Profile Module
// ==============================================================================
import * as AWS from "@alchemy.run/aws";
import type { PolicyDocument } from "@alchemy.run/aws/IAM/Policy";
import * as Effect from "effect/Effect";
import * as Infra from "@stackpanel/infra";

interface InlinePolicy {
  name: string;
  document: PolicyDocument;
}

interface AwsIamInputs {
  role: {
    name: string;
    assumeRolePolicy?: PolicyDocument | null;
    managedPolicyArns?: string[];
    inlinePolicies?: InlinePolicy[];
    tags?: Record<string, string>;
  };
  instanceProfile?: {
    name?: string | null;
    tags?: Record<string, string>;
  };
}

const infra = Infra.make("aws-iam");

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

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<AwsIamInputs>();

  const role = yield* AWS.IAM.Role(infra.id("role"), {
    roleName: inputs.role.name,
    assumeRolePolicyDocument: inputs.role.assumeRolePolicy ?? EC2_ASSUME_ROLE_POLICY,
    description: `EC2 role for ${inputs.role.name}`,
    managedPolicyArns: inputs.role.managedPolicyArns ?? [],
    inlinePolicies: Object.fromEntries(
      (inputs.role.inlinePolicies ?? []).map((policy) => [policy.name, policy.document]),
    ),
    tags: inputs.role.tags,
  });

  const instanceProfile = yield* AWS.IAM.InstanceProfile(infra.id("instance-profile"), {
    instanceProfileName: inputs.instanceProfile?.name ?? `${inputs.role.name}-profile`,
    roleName: role.roleName,
    tags: inputs.instanceProfile?.tags,
  });

  return {
    roleArn: role.roleArn,
    roleName: role.roleName,
    instanceProfileArn: instanceProfile.instanceProfileArn,
    instanceProfileName: instanceProfile.instanceProfileName,
  };
});
