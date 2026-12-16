import type { PolicyDocument } from "@alchemy.run/aws/IAM/Policy";
import type { Input } from "alchemy/Input";

export const OIDC_PROVIDER_URL = "token.actions.githubusercontent.com";

/** GitHub's OIDC certificate thumbprint, as earlier releases registered it. */
export const GITHUB_OIDC_THUMBPRINT = "6938fd4d98bab03faadb97b34396831e3780aea1";

export type OidcInputs = {
  provider: "github-actions" | "flyio" | "roles-anywhere" | string;
  githubActions: {
    org: string;
    repo: string;
  };
  flyio: {
    orgId: string;
    appName: string;
  };
  rolesAnywhere: {
    trustAnchorArn: string;
  };
};

export function githubActionsProviderArn(accountId: string): string {
  return `arn:aws:iam::${accountId}:oidc-provider/${OIDC_PROVIDER_URL}`;
}

export function buildAssumeRolePolicy(inputs: OidcInputs, accountId: string): PolicyDocument {
  switch (inputs.provider) {
    case "github-actions": {
      const { org, repo } = inputs.githubActions;
      return {
        Version: "2012-10-17" as const,
        Statement: [
          {
            Effect: "Allow" as const,
            Principal: {
              Federated: githubActionsProviderArn(accountId),
            },
            Action: ["sts:AssumeRoleWithWebIdentity"],
            Condition: {
              StringEquals: {
                [`${OIDC_PROVIDER_URL}:aud`]: "sts.amazonaws.com",
              },
              StringLike: {
                [`${OIDC_PROVIDER_URL}:sub`]: `repo:${org}/${repo}:*`,
              },
            },
          },
        ],
      };
    }

    case "flyio": {
      const { orgId, appName } = inputs.flyio;
      const flyOidcUrl = `oidc.fly.io/${orgId}`;
      return {
        Version: "2012-10-17" as const,
        Statement: [
          {
            Effect: "Allow" as const,
            Principal: {
              Federated: `arn:aws:iam::${accountId}:oidc-provider/${flyOidcUrl}`,
            },
            Action: ["sts:AssumeRoleWithWebIdentity"],
            Condition: {
              StringEquals: {
                [`${flyOidcUrl}:aud`]: "sts.amazonaws.com",
              },
              StringLike: {
                [`${flyOidcUrl}:sub`]: `${orgId}:${appName}:*`,
              },
            },
          },
        ],
      };
    }

    case "roles-anywhere":
      return {
        Version: "2012-10-17" as const,
        Statement: [
          {
            Effect: "Allow" as const,
            Principal: {
              Service: "rolesanywhere.amazonaws.com",
            },
            Action: ["sts:AssumeRole", "sts:TagSession", "sts:SetSourceIdentity"],
            Condition: {
              ArnEquals: {
                "aws:SourceArn": inputs.rolesAnywhere.trustAnchorArn,
              },
            },
          },
        ],
      };

    default:
      return {
        Version: "2012-10-17" as const,
        Statement: [],
      };
  }
}

/**
 * Key policy that delegates access to IAM: principals in the account use
 * the key when an IAM policy grants it, as the role's inline policy does.
 */
export function buildKmsKeyPolicy(accountId: string): PolicyDocument {
  return {
    Version: "2012-10-17",
    Statement: [
      {
        Effect: "Allow",
        Principal: {
          AWS: `arn:aws:iam::${accountId}:root`,
        },
        Action: ["kms:*"],
        Resource: "*",
      },
    ],
  };
}

export function buildRoleKmsInlinePolicy(alias: string, keyArn: Input<string>) {
  return {
    Version: "2012-10-17" as const,
    Statement: [
      {
        Effect: "Allow" as const,
        Action: ["kms:Decrypt", "kms:Encrypt", "kms:GenerateDataKey*", "kms:DescribeKey"],
        Resource: keyArn,
      },
      {
        Effect: "Allow" as const,
        Action: ["kms:Decrypt"],
        Resource: "*",
        Condition: {
          StringLike: {
            "kms:RequestAlias": `alias/${alias}`,
          },
        },
      },
    ],
  };
}
