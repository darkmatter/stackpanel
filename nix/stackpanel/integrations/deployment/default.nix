# ==============================================================================
# Deployment Module
#
# Aggregates the bundled providers. External modules (e.g. Alchemy, Fly)
# register additional hosts and deploy backends.
#
# Includes:
#   - cloudflare: Cloudflare Workers (edge, serverless)
#   - aws: AWS EC2 deployments
# ==============================================================================
{ lib, config, ... }:
{
  imports = [
    ./cloudflare # Cloudflare Workers (edge)
    ./aws # AWS EC2 deployments
  ];

  options.stackpanel.deployment = {
    enable = lib.mkEnableOption "deployment module" // {
      default = true;
    };
    defaultHost = lib.mkOption {
      type = lib.types.enum (builtins.attrNames config.stackpanel.deploymentHosts);
      default = "cloudflare";
      description = "Registered deployment host to use when an app does not specify a host.";
      example = "aws";
    };
  };

  # Preserve the bundled host choices, including Vercel as a configuration
  # target. Cloudflare and external providers (e.g. Fly, Alchemy) register themselves.
  config.stackpanel.deploymentHosts = {
    aws = {
      label = "AWS";
      module = "infra";
    };
    vercel = {
      label = "Vercel";
      module = "deploy";
    };
  };
}
