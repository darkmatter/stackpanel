// ==============================================================================
// AWS Key Pairs Module
//
// Imports public keys as EC2 key pairs, named by their map key.
// ==============================================================================
import * as AWS from "@alchemy.run/aws";
import * as Alchemy from "alchemy";
import * as Effect from "effect/Effect";
import * as Infra from "@stackpanel/infra";

interface KeyPairInput {
  publicKey: string;
  tags?: Record<string, string>;
  /** Delete the key pair from EC2 when it leaves the stack (default true). */
  destroyOnDelete?: boolean;
}

interface AwsKeyPairsInputs {
  keys: Record<string, KeyPairInput>;
}

const infra = Infra.make("aws-key-pairs");

export default Effect.gen(function* () {
  const inputs = yield* infra.inputs<AwsKeyPairsInputs>();

  const keyPairs = yield* Effect.forEach(Object.entries(inputs.keys ?? {}), ([keyName, key]) =>
    AWS.EC2.KeyPair(infra.id(keyName), {
      keyName,
      publicKeyMaterial: key.publicKey,
      tags: key.tags,
    }).pipe(Alchemy.RemovalPolicy.retain(key.destroyOnDelete === false)),
  );

  return {
    keyNames: Infra.json(keyPairs.map((keyPair) => keyPair.keyName)),
    keyPairIds: Infra.json(
      Object.fromEntries(
        Object.keys(inputs.keys ?? {}).map((keyName, index) => [keyName, keyPairs[index]!.keyPairId]),
      ),
    ),
  };
});
