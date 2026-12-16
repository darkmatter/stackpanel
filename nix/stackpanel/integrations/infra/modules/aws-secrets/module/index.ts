// ==============================================================================
// AWS Secrets Infra Module
//
// IAM role (assumable through OIDC), KMS key + alias for encrypting secrets,
// and the GitHub Actions OIDC provider.
//
// The KMS key policy delegates to IAM (account root), and the role's inline
// policy grants the key, so the key and role never reference each other.
//
// KMS keys have no name Alchemy can adopt. When the alias already points at
// a key this stack does not manage — one an earlier stackpanel release
// created — the module keeps using that key instead of creating a new one.
// ==============================================================================
import * as AWS from "@alchemy.run/aws";
import * as kms from "@distilled.cloud/aws/kms";
import * as Alchemy from "alchemy";
import * as Effect from "effect/Effect";
import * as Infra from "@stackpanel/infra";
import { environment } from "@stackpanel/infra/aws";
import {
  buildAssumeRolePolicy,
  buildKmsKeyPolicy,
  buildRoleKmsInlinePolicy,
  GITHUB_OIDC_THUMBPRINT,
  githubActionsProviderArn,
  OIDC_PROVIDER_URL,
  type OidcInputs,
} from "./policies";

interface AwsSecretsInputs {
  projectName: string;
  kms: { alias: string; deletionWindowDays: number };
  iam: { roleName: string; additionalPolicies?: string[] };
  oidc: OidcInputs;
}

const infra = Infra.make("aws-secrets");

/**
 * The key `alias/<alias>` points at, when this stack does not own it.
 * Keys this stack created carry Alchemy's ownership tags.
 */
const unmanagedAliasTarget = (alias: string) =>
  Effect.gen(function* () {
    const stack = yield* Alchemy.Stack;
    const stage = yield* Alchemy.Stage;
    const described = yield* kms
      .describeKey({ KeyId: `alias/${alias}` })
      .pipe(Effect.catchTag("NotFoundException", () => Effect.succeed(undefined)));
    const keyId = described?.KeyMetadata?.KeyId;
    if (!keyId || described?.KeyMetadata?.KeyState === "PendingDeletion") return undefined;
    const tags = yield* kms.listResourceTags({ KeyId: keyId });
    const owned = (tags.Tags ?? []).some(
      (tag) => tag.TagKey === "alchemy::stack" && tag.TagValue === stack.name,
    ) &&
      (tags.Tags ?? []).some((tag) => tag.TagKey === "alchemy::stage" && tag.TagValue === stage);
    return owned ? undefined : keyId;
  });

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<AwsSecretsInputs>();
  const { accountId } = yield* environment;

  const tags = {
    Project: inputs.projectName,
    ManagedBy: "stackpanel-infra",
  };

  const oidcProviderArn =
    inputs.oidc.provider === "github-actions"
      ? (yield* AWS.IAM.OpenIDConnectProvider(infra.id("oidc"), {
          url: `https://${OIDC_PROVIDER_URL}`,
          clientIDList: ["sts.amazonaws.com"],
          thumbprintList: [GITHUB_OIDC_THUMBPRINT],
          tags,
        })).openIDConnectProviderArn
      : githubActionsProviderArn(accountId);

  const existingKeyId = yield* unmanagedAliasTarget(inputs.kms.alias);
  const key = existingKeyId
    ? AWS.KMS.Key.lookup({ keyId: existingKeyId })
    : yield* AWS.KMS.Key(infra.id("kms-key"), {
        description: `KMS key for encrypting ${inputs.projectName} secrets`,
        enableKeyRotation: true,
        deletionWindow: `${inputs.kms.deletionWindowDays} days`,
        policy: buildKmsKeyPolicy(accountId),
        tags: { Name: inputs.kms.alias, ...tags },
      });

  const alias = yield* AWS.KMS.Alias(infra.id("kms-alias"), {
    aliasName: `alias/${inputs.kms.alias}`,
    targetKeyId: key.keyId,
  });

  const role = yield* AWS.IAM.Role(infra.id("role"), {
    roleName: inputs.iam.roleName,
    assumeRolePolicyDocument: buildAssumeRolePolicy(inputs.oidc, accountId),
    description: `IAM role for ${inputs.projectName} secrets access`,
    managedPolicyArns: inputs.iam.additionalPolicies ?? [],
    inlinePolicies: {
      [`${inputs.iam.roleName}-kms-policy`]: buildRoleKmsInlinePolicy(inputs.kms.alias, key.keyArn),
    },
    tags,
  });

  return {
    roleArn: role.roleArn,
    roleName: role.roleName,
    kmsKeyArn: key.keyArn,
    kmsKeyId: key.keyId,
    kmsAliasName: alias.aliasName,
    oidcProviderArn,
  };
});
