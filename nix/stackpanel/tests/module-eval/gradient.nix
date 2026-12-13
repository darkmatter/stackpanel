# Gradient binary-cache integration: derived cache URL, NIX_CONFIG/env exports,
# @gen/config serialization, and unknown-option rejection.
{ lib, pkgs }:
let
  evaluate =
    extra:
    (lib.evalModules {
      specialArgs = {
        inherit pkgs lib;
        inputs = { };
        self.outPath = ../..;
        localFlake = null;
        isGlobalEval = false;
      };
      modules = [
        ../..
        {
          stackpanel.enable = true;
          stackpanel.name = "gradient-eval";
          stackpanel.process-compose.enable = false;
        }
        extra
      ];
    }).config.stackpanel;

  enabled = evaluate {
    stackpanel.binary-cache = {
      enable = true;
      gradient = {
        enable = true;
        server = "https://gradient.darkmatter.io///";
        cache = "main";
        public-key = "gradient.darkmatter.io-main:AAAA";
        netrc-file = "/etc/nix/netrc";
      };
    };
    stackpanel.codegen.config.enable = true;
  };
  gradientCfg = enabled.binary-cache.gradient;
  hookText = builtins.concatStringsSep "\n" (enabled.devshell.hooks.before or [ ]);
  configText = enabled.files.entries."packages/gen/config/src/config.ts".text;

  publicOnly = evaluate {
    stackpanel.binary-cache = {
      enable = true;
      gradient = {
        enable = true;
        server = "https://public.gradient.ci";
        cache = "main";
        public-key = "public.gradient.ci-main:BBBB";
      };
    };
  };
  publicHookText = builtins.concatStringsSep "\n" (publicOnly.devshell.hooks.before or [ ]);

  disabled = evaluate {
    stackpanel.binary-cache = {
      enable = true;
      gradient = {
        enable = false;
        server = "https://gradient.darkmatter.io";
        cache = "main";
        public-key = "gradient.darkmatter.io-main:AAAA";
      };
    };
  };
  disabledHookText = builtins.concatStringsSep "\n" (disabled.devshell.hooks.before or [ ]);

  check = name: actual: expected: {
    name = "Gradient: ${name}";
    inherit actual expected;
  };
in
[
  (check "normalizes trailing slashes on server URL" gradientCfg.server
    "https://gradient.darkmatter.io"
  )
  (check "derives cacheUrl from server and cache name" gradientCfg.cacheUrl
    "https://gradient.darkmatter.io/cache/main"
  )
  (check "exports GRADIENT_SERVER in devshell hook"
    (lib.hasInfix "export GRADIENT_SERVER=${lib.escapeShellArg "https://gradient.darkmatter.io"}" hookText)
    true
  )
  (check "exports GRADIENT_CACHE in devshell hook"
    (lib.hasInfix "export GRADIENT_CACHE=${lib.escapeShellArg "main"}" hookText)
    true
  )
  (check "exports GRADIENT_CACHE_URL in devshell hook"
    (lib.hasInfix "export GRADIENT_CACHE_URL=${lib.escapeShellArg "https://gradient.darkmatter.io/cache/main"}" hookText)
    true
  )
  (check "exports GRADIENT_PUBLIC_KEY in devshell hook"
    (lib.hasInfix "export GRADIENT_PUBLIC_KEY=${lib.escapeShellArg "gradient.darkmatter.io-main:AAAA"}" hookText)
    true
  )
  (check "appends extra-substituters to NIX_CONFIG"
    (lib.hasInfix "extra-substituters = https://gradient.darkmatter.io/cache/main" hookText)
    true
  )
  (check "appends extra-trusted-public-keys to NIX_CONFIG"
    (lib.hasInfix "extra-trusted-public-keys = gradient.darkmatter.io-main:AAAA" hookText)
    true
  )
  (check "appends netrc-file to NIX_CONFIG when configured"
    (lib.hasInfix "netrc-file = /etc/nix/netrc" hookText)
    true
  )
  (check "omits netrc-file from NIX_CONFIG for public caches"
    (lib.hasInfix "netrc-file =" publicHookText)
    false
  )
  (check "omits Gradient hook exports when disabled"
    (lib.hasInfix "GRADIENT_CACHE_URL" disabledHookText)
    false
  )
  (check "serializes gradient binaryCache fields in @gen/config"
    (lib.hasInfix ''"gradient":{"cache":"main","cacheUrl":"https://gradient.darkmatter.io/cache/main","enable":true,"publicKey":"gradient.darkmatter.io-main:AAAA","server":"https://gradient.darkmatter.io"}'' configText)
    true
  )
  (check "excludes netrc-file from @gen/config" (lib.hasInfix "/etc/nix/netrc" configText) false)
  (check "rejects unknown option under binary-cache.gradient" ((builtins.tryEval (
    builtins.deepSeq
      (evaluate {
        stackpanel.binary-cache.gradient.nonexistentOption = true;
      }).binary-cache.gradient
      true
  )).success
  ) false)
]
