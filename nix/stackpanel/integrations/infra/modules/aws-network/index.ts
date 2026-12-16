// ==============================================================================
// AWS Network Discovery Module
//
// Resolves VPC + subnet IDs (the account's default VPC unless given) while
// the stack is planned, and emits them as JSON outputs.
// ==============================================================================
import * as ec2 from "@distilled.cloud/aws/ec2";
import * as Data from "effect/Data";
import * as Effect from "effect/Effect";
import * as Infra from "@stackpanel/infra";

interface AwsNetworkInputs {
  region?: string | null;
  vpc?: {
    id?: string | null;
    useDefault?: boolean;
  };
  subnets?: {
    ids?: string[];
    useDefault?: boolean;
  };
}

class AwsNetworkError extends Data.TaggedError("AwsNetworkError")<{ readonly message: string }> {}

const infra = Infra.make("aws-network");

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<AwsNetworkInputs>();
  const region = inputs.region ? { region: inputs.region } : {};

  let vpcId = inputs.vpc?.id ?? null;
  if (!vpcId && inputs.vpc?.useDefault !== false) {
    const vpcs = yield* ec2.describeVpcs({
      Filters: [{ Name: "isDefault", Values: ["true"] }],
      ...region,
    });
    vpcId = vpcs.Vpcs?.[0]?.VpcId ?? null;
  }
  if (!vpcId) {
    return yield* new AwsNetworkError({ message: "aws-network: unable to resolve VPC ID" });
  }

  let subnetIds = inputs.subnets?.ids ?? [];
  let subnetAzs: string[] = [];
  if (subnetIds.length === 0 && inputs.subnets?.useDefault !== false) {
    const subnets = yield* ec2.describeSubnets({
      Filters: [{ Name: "vpc-id", Values: [vpcId] }],
      ...region,
    });
    subnetIds = (subnets.Subnets ?? []).flatMap((subnet) => (subnet.SubnetId ? [subnet.SubnetId] : []));
    subnetAzs = (subnets.Subnets ?? []).flatMap((subnet) =>
      subnet.AvailabilityZone ? [subnet.AvailabilityZone] : [],
    );
  }

  return {
    vpcId,
    subnetIds: JSON.stringify(subnetIds),
    subnetAzs: JSON.stringify(subnetAzs),
  };
});
