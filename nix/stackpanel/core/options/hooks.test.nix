# Standalone evaluation summary. Supply the project's pkgs instead of using
# <nixpkgs> so the same cases also run in the pure moduleEval flake output.
{ pkgs }:
let
  inherit (pkgs) lib;
  evaluate = specialArgs: hooks: (lib.evalModules {
    specialArgs = { inherit pkgs; } // specialArgs;
    modules = [ ./hooks.nix { stackpanel.hooks = hooks; } ];
  }).config.stackpanel.hooksList;
  inline.exec = "echo ok";
  sample = builtins.head (evaluate { } { update."lint/workspace" = inline; });
  order = map (h: h.id) (evaluate { } {
    setup.one = inline;
    codegen.one = inline;
    deploy.one = inline;
    update = {
      zz = inline;
      b = inline // { module = "a"; };
      c = inline // { module = "a"; };
      a = inline // { module = "b"; };
      later-pre = inline // { phase = "pre"; priority = 200; };
      earlier-post = inline // { priority = -1; };
      disabled = { enable = false; workingDir = "/invalid"; };
    };
  });
  rejects = hook: !(builtins.tryEval (
    builtins.deepSeq (evaluate { } { setup.bad = hook; }) true
  )).success;
  allTests = [
    {
      name = "hooks: inline executable and CLI wire defaults";
      got = sample;
      passed = builtins.removeAttrs sample [ "scriptPath" "scriptDrvPath" ] == {
        id = "update:lint/workspace";
        command = "update";
        name = "lint/workspace";
        module = null;
        description = null;
        phase = "post";
        priority = 100;
        timeout = 300;
        continueOnError = false;
        workingDir = null;
        when.fileExists = [ ];
      }
      && lib.hasPrefix "${builtins.storeDir}/" sample.scriptPath
      && lib.hasSuffix "/bin/hook-update-lint-workspace" sample.scriptPath
      && builtins.hasContext sample.scriptPath
      && lib.hasPrefix "${builtins.storeDir}/" sample.scriptDrvPath
      && lib.hasSuffix "-hook-update-lint-workspace.drv" sample.scriptDrvPath;
    }
    {
      name = "hooks: disabled hooks omitted; command, phase, priority, owner, name order";
      got = order;
      passed = order == [
        "codegen:one" "deploy:one" "setup:one"
        "update:later-pre" "update:earlier-post" "update:zz" "update:b" "update:c" "update:a"
      ];
    }
    {
      name = "hooks: missing, conflicting and unknown script sources rejected";
      passed = builtins.all rejects [ { } (inline // { path = ./hooks.nix; }) { scriptRef = "absent"; } ];
    }
    {
      name = "hooks: workingDir must stay inside the project";
      passed = builtins.all (workingDir: rejects (inline // { inherit workingDir; })) [
        "" "/abs" "../escape" "nested/../escape"
      ];
    }
    {
      name = "hooks: a null package set needs no hook sources";
      passed = evaluate { pkgs = null; } { deploy.unavailable = { }; } == [ ];
    }
  ];
  failedTests = builtins.filter (t: !t.passed) allTests;
in
{
  total = builtins.length allTests;
  passed = builtins.length allTests - builtins.length failedTests;
  failed = builtins.length failedTests;
  allPassed = failedTests == [ ];
  results = map (t: { inherit (t) name passed; }) allTests;
  failedDetails = failedTests;
}
