{
  deploymentOptionNames,
  topLevelOptionNames,
  ...
}:
[
  {
    name = "core deployment namespace no longer bundles legacy alchemy";
    actual = builtins.elem "alchemy" deploymentOptionNames;
    expected = false;
  }
  {
    name = "top-level option namespace leaves alchemy to the standalone registry module";
    actual = builtins.elem "alchemy" topLevelOptionNames;
    expected = false;
  }
]
