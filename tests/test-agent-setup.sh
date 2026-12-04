#!/usr/bin/env bash
# Exercise the real setup CLI with deterministic agent and Nix stand-ins.
# Run inside the devshell. No model credentials, network, or Nix builds required.
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
test_dir="$(mktemp -d "${TMPDIR:-/tmp}/stackpanel-agent-test.XXXXXX")"
trap 'rm -rf "$test_dir"' EXIT
test_binary="${STACKPANEL_TEST_BINARY:-$test_dir/stack}"
if [[ -z "${STACKPANEL_TEST_BINARY:-}" ]]; then
  go -C "$project_root/apps/stackpanel-go" build -o "$test_binary" .
fi

python3 - "$test_dir" "$test_binary" <<'PY'
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

work = Path(sys.argv[1])
binary = str(Path(sys.argv[2]).resolve())
bin_dir = work / "bin"
bin_dir.mkdir()

# Fake agent and Nix executables log calls and verify the exact CLI arguments,
# sanitized environment, Git intent-to-add exposure, and nix develop verification.
fake = bin_dir / "fake.py"
fake.write_text(r'''#!/usr/bin/env python3
import json
import os
from pathlib import Path
import subprocess
import sys

state = Path(os.environ["AGENT_SETUP_TEST_STATE"])
root = Path((state / "target-root").read_text()) if (state / "target-root").exists() else state / "repo"
new_repo = state.name in ("new-repository", "resume-new", "resume-tmp")
args = sys.argv[1:]
tool = Path(sys.argv[0]).name

def record(event):
    with (state / "calls.jsonl").open("a") as output:
        output.write(json.dumps(event) + "\n")

def clean_environment():
    stale = [key for key in os.environ if key != "STACKPANEL_USER_CONFIG" and key.startswith(("STACKPANEL_", "__STACKPANEL_", "DIRENV_"))]
    assert not stale, "inherited caller environment: " + ", ".join(stale)
    assert "IN_NIX_SHELL" not in os.environ

def emit_message(message):
    rendered = message if isinstance(message, str) else json.dumps(message)
    malformed = ((state.name in ("malformed-plan", "malformed-permanent") and phase == "inspection") or
                 (state.name in ("malformed-complete", "claude-malformed-complete") and phase == "setup") or
                 (state.name == "malformed-repair" and phase == "repair"))
    if malformed:
        (state / "valid-reply").write_text(rendered)
        rendered = rendered[:-2] # Missing more than the outer brace so format recovery is exercised.
    if tool == "claude":
        denials = [] if phase in ("inspection", "formatting") else [
            {"tool_name": "Glob", "tool_input": {"pattern": "/nix/store/*stackpanel*/**/*.nix"}},
            {"tool_name": "Glob", "tool_input": {"pattern": "/outside/skills/**/SKILL.md"}}]
        print(json.dumps({"type": "result", "subtype": "success", "is_error": False,
                          "result": rendered, "permission_denials": denials}))
        return
    print(json.dumps({"type": "item.completed", "item": {
        "type": "agent_message", "text": rendered}}))
    print(json.dumps({"type": "turn.completed"}))

if tool in ("codex", "claude"):
    assert not os.environ.get("AGENT_SETUP_TEST_DISABLE_AGENT"), "verification retry should not need a coding agent"
    if "--version" in args:
        print("codex-cli 0.100.0")
    elif "--help" in args:
        print("exec --json --sandbox read-only workspace-write --color --config -c --print --output-format stream-json --permission-mode plan acceptEdits --strict-mcp-config --mcp-config --settings")
    else:
        clean_environment()
        root = Path.cwd()
        (state / "target-root").write_text(str(root))
        prompt = sys.stdin.read()
        phase = "formatting" if "This is a formatting retry only." in prompt else next(
            name for name in ("inspection", "setup", "repair") if "phase " + name + "." in prompt)
        record({"tool": tool, "phase": phase, "args": args})
        if tool == "codex":
            assert "--json" in args and args[-1] == "-"
            sandbox = args[args.index("--sandbox") + 1]
            assert sandbox == ("read-only" if phase in ("inspection", "formatting") else "workspace-write")
        else:
            assert args[args.index("--permission-mode") + 1] == ("plan" if phase in ("inspection", "formatting") else "acceptEdits")
            assert args[args.index("--tools") + 1] == ("Read,Glob,Grep" if phase in ("inspection", "formatting") else "Read,Glob,Grep,Edit,Write")
        if phase == "formatting":
            assert "Do not use tools" in prompt
            original = (state / "valid-reply").read_text()
            if state.name == "malformed-permanent" and not (state / "retry").exists():
                original = original[:-2]
            emit_message(original)
            sys.exit(0)
        assert '"optionSchema"' in prompt and '.tooling.dev.package"' in prompt, "agent did not receive pinned app schema"
        if phase == "inspection":
            assert "onboarding verifies only that nix develop succeeds cleanly" in prompt
            if (new_repo or state.name == "resume-inspection") and '"values":["Python"]' not in prompt:
                if new_repo:
                    assert "Setup mode: new" in prompt
                emit_message({"status": "needs_input", "questions": [{
                    "id": "language", "prompt": "Language?", "kind": "single",
                    "options": ["Python"], "default": ["Python"], "required": True}]})
                sys.exit(0)
            if state.name == "resume-inspection" and not (state / "interrupted").exists():
                (state / "interrupted").touch()
                print("fixture agent disconnected after receiving answers", file=sys.stderr)
                sys.exit(1)
            if state.name.startswith("resume-") and (state / "retry").exists():
                assert "Resuming saved onboarding" in prompt
            # New and existing repositories both omit expectations.files, expectations.commands, and prepare.
            plan = {
                "summary": "Configure the web app",
                "expectations": {
                    "version": 1,
                    "config": [{"path": ["apps", "web"], "exists": True}],
                    "requiredChecks": [],
                },
            }
            emit_message({"status": "plan", "plan": plan})
        else:
            assert "Do not invoke stack setup, nix, direnv" in prompt
            assert "Do not create or edit flake.lock yourself" in prompt
            assert "locks the flake, and verifies with nix develop" in prompt
            assert (root / "flake.nix").is_file(), "host did not scaffold before the sandboxed agent"
            assert (root / ".stack/config.nix").is_file(), "host did not write template configuration"
            if new_repo:
                assert not (root / "flake.lock").exists(), "locking must wait for the app's input edits"
                (root / "app.py").write_text('from helpers import greet\n')
                (root / "helpers.py").write_text('def greet(name):\n    return "Hello, " + name\n')
            (root / ".stack/onboarded.nix").write_text("{ onboarded = true; }\n")
            if state.name == "dirty-repository":
                subprocess.run(["git", "-c", "user.name=Stackpanel Test", "-c", "user.email=test@example.invalid",
                                "-c", "commit.gpgsign=false", "commit", "--allow-empty", "--only", "-qm", "during setup"],
                               cwd=root, check=True)
                with (root / "unrelated.txt").open("a") as output:
                    output.write("agent staged edit\n")
                subprocess.run(["git", "add", "--", "unrelated.txt"], cwd=root, check=True)
                with (root / "unrelated.txt").open("a") as output:
                    output.write("agent unstaged edit\n")
            if phase == "repair":
                assert "This is the single repair attempt. Fix this nix develop / flake failure:" in prompt
                if state.name in ("lock-repair", "lock-failure"):
                    assert "flake locking failed" in prompt and "fixture lock error" in prompt
                else:
                    assert "nix develop failed" in prompt and "fixture devshell evaluation failed: missing apps.web" in prompt, \
                        "repair did not receive nix develop failure"
            if state.name in ("resume-agent", "resume-new", "resume-tmp") and not (state / "interrupted").exists():
                (state / "interrupted").touch()
                emit_message({"status": "blocked", "summary": "fixture interrupted after partial output"})
                sys.exit(0)
            if state.name.startswith("resume-") and (state / "retry").exists():
                assert "Resuming saved onboarding" in prompt
                if new_repo or state.name == "resume-inspection":
                    assert '"values":["Python"]' in prompt
            configured = (
                state.name in ("malformed-plan", "malformed-complete", "malformed-permanent", "claude-malformed-complete")
                or new_repo
                or state.name in ("dirty-repository", "resume-agent", "resume-inspection", "resume-verify", "resume-kill", "resume-complete")
                or (phase == "repair" and state.name in ("repair-success", "lock-repair", "claude-read-denial", "malformed-repair"))
                or (phase == "repair" and state.name == "resume-repair" and (state / "retry").exists())
            )
            (root / ".stack/config.nix").write_text(
                "{ enable = true; " + ("apps.web = {}; " if configured else "") + "}\n")
            emit_message({"status": "complete", "summary": "Setup is complete"})
elif args[:2] == ["flake", "metadata"]:
    clean_environment()
    record({"tool": tool, "args": args})
    print(json.dumps({"url": "github:fixture/stackpanel/" + "a" * 40,
                      "locked": {"rev": "a" * 40}}))
elif args[:2] == ["flake", "lock"]:
    clean_environment()
    assert args[:4] == ["flake", "lock", ".", "--output-lock-file"] and len(args) == 5
    output = Path(args[4])
    assert not output.is_relative_to(root), "lock output must not let Nix stage repository files"
    index = subprocess.check_output(["git", "ls-files", "--stage", "--debug", "-z",
                                    "--", ".stack/onboarded.nix"], cwd=root)
    flags = int(index.split(b"\tflags: ")[-1].strip(), 16)
    assert flags & 0x20000000, "new Nix input is not visible through intent-to-add before flake lock"
    record({"tool": tool, "args": args, "lock": True})
    marker = state / "lock-attempted"
    if state.name == "lock-failure" or (state.name == "lock-repair" and not marker.exists()):
        marker.touch()
        print("fixture lock error", file=sys.stderr)
        sys.exit(1)
    lock = root / "flake.lock"
    output.write_bytes(lock.read_bytes() if lock.exists() else b'{"version":7,"root":"root","nodes":{"root":{}}}\n')
elif args and args[0] == "eval":
    record({"tool": tool, "args": args})
    if any("#lib.initTemplates.default" in arg for arg in args):
        print(json.dumps({"flake.nix": "{ outputs = _: {}; }\n", ".stack/config.nix": "{ enable = true; }\n"}))
    elif any("#lib.initAddons" in arg for arg in args):
        print("{}")
    elif "--expr" in args and "flake.lib.getOptions" in args[-1]:
        clean_environment()
        assert "--impure" not in args
        assert "--no-update-lock-file" in args and "--no-write-lock-file" in args
        assert 'builtins.getFlake "github:fixture/stackpanel/' + "a" * 40 + '"' in args[-1]
        print(json.dumps([{"name": "apps.<name>.tooling.dev.package", "type": "package", "description": "Tool binary package"}]))
    else:
        raise AssertionError("unexpected evaluation: " + repr(args))
elif args and args[0] == "develop":
    clean_environment()
    assert (root / "flake.lock").is_file(), "host did not lock before devshell entry"
    assert args == ["develop", ".", "--no-update-lock-file", "--no-write-lock-file", "--command", "true"], \
        "expected nix develop --command true only, got: " + repr(args)
    index = subprocess.check_output(["git", "ls-files", "--stage", "--debug", "-z",
                                    "--", ".stack/onboarded.nix"], cwd=root)
    flags = int(index.split(b"\tflags: ")[-1].strip(), 16)
    assert flags & 0x20000000, "new Nix input is not visible through intent-to-add"
    if new_repo:
        for rel in ("app.py", "helpers.py", "flake.lock"):
            assert subprocess.check_output(["git", "ls-files", "--", rel], cwd=root) == (rel + "\n").encode(), \
                f"{rel} must be visible before devshell entry"
    record({"tool": tool, "args": args, "develop": True})
    if state.name in ("resume-verify", "resume-kill") and not (state / "interrupted").exists():
        import signal
        import time
        (state / "interrupted").touch()
        os.kill(os.getppid(), signal.SIGKILL if state.name == "resume-kill" else signal.SIGTERM)
        if state.name == "resume-kill":
            sys.exit(0)
        time.sleep(30) # the host must cancel this process group
        raise AssertionError("host failed to cancel interrupted nix develop")
    if "apps.web" not in (root / ".stack/config.nix").read_text():
        print("error: fixture devshell evaluation failed: missing apps.web in .stack/config.nix", file=sys.stderr)
        sys.exit(1)
    sys.exit(0)
else:
    raise AssertionError("unexpected tool command: " + tool + " " + repr(args))
''')
fake.chmod(0o755)
for name in ("codex", "claude", "nix"):
    (bin_dir / name).symlink_to(fake.name)

for name, expected_success in (("repair-success", True), ("permanent-failure", False),
                               ("dirty-repository", True), ("new-repository", True),
                               ("lock-repair", True), ("lock-failure", False),
                               ("claude-read-denial", True), ("claude-read-denial-failure", False),
                               ("resume-agent", False), ("resume-inspection", False),
                               ("resume-verify", False), ("resume-new", False),
                               ("resume-tmp", False), ("resume-repair", False),
                               ("resume-kill", False), ("resume-user-fix", False),
                               ("resume-complete", True), ("malformed-plan", True),
                               ("malformed-complete", True), ("malformed-repair", True),
                               ("malformed-permanent", False), ("claude-malformed-complete", True)):
    state = work / name
    root = state / "repo"
    (root / ".stack").mkdir(parents=True)
    (root / "flake.nix").write_text("{ outputs = _: { existing = true; }; }\n")
    (root / "flake.lock").write_text('{"version":7,"root":"root","nodes":{"root":{}}}\n')
    (root / ".stack/config.nix").write_text("{ enable = true; }\n")
    (root / "unrelated.txt").write_text("committed\n")

    def git(*args):
        return subprocess.check_output(["git", "-C", str(root), *args], stderr=subprocess.DEVNULL)

    def assert_intent_to_add(path):
        entry = git("ls-files", "--stage", "--debug", "-z", "--", path)
        assert entry, f"{path} is not visible to Git-backed Nix"
        flags = int(entry.split(b"\tflags: ")[-1].strip(), 16)
        assert flags & 0x20000000, f"{path} was not marked intent-to-add"
        assert git("diff", "--cached", "--", path) == b"", f"{path} has staged contents"

    git("init", "-q")
    git("add", ".")
    git("-c", "user.name=Stackpanel Test", "-c", "user.email=test@example.invalid",
        "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
    original_head = git("rev-parse", "HEAD")
    (root / "unrelated.txt").write_text("staged change\n")
    git("add", "unrelated.txt")
    (root / "unrelated.txt").write_text("staged change\nunstaged change\n")
    staged = git("diff", "--cached", "--", "unrelated.txt")
    unstaged = git("diff", "--", "unrelated.txt")
    original_flake = (root / "flake.nix").read_bytes()
    original_lock = (root / "flake.lock").read_bytes()

    env = dict(os.environ)
    env.update({"PATH": str(bin_dir) + os.pathsep + env["PATH"],
        "AGENT_SETUP_TEST_STATE": str(state), "XDG_CONFIG_HOME": str(state / "user-config"),
        "STACKPANEL_USER_CONFIG": str(state / "user-config/stackpanel/stackpanel.yaml"),
        "STACKPANEL_ROOT": str(state / "wrong-repository"),
        "STACKPANEL_CONFIG_JSON": "/invalid/inherited-config.json",
        "STACKPANEL_FILES_MANIFEST": "/invalid/inherited-manifest.json",
        "__STACKPANEL_HOOK_RAN": "1", "DIRENV_DIR": "/invalid/caller"})
    provider = "claude" if name.startswith("claude-") else "codex"
    arguments = [binary, "setup", "--experimental-agent=" + provider, "--yes", "--no-runtime",
        "--flake", "github:fixture/stackpanel"]
    if name in ("new-repository", "resume-new"):
        shutil.rmtree(root)
        arguments += ["--new", str(root)]
    if name == "resume-agent":
        arguments += ["--agent-log", str(state / "agent.jsonl")]
    if name == "resume-tmp":
        arguments += ["--tmp"]
    invocation_dir = state if name in ("new-repository", "resume-new", "resume-tmp") else root
    result = subprocess.run(arguments, cwd=invocation_dir, env=env,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    (state / "output.log").write_text(result.stdout + result.stderr)
    if (result.returncode == 0) != expected_success:
        raise AssertionError(name + " produced unexpected status:\n" + result.stdout + result.stderr)

    calls = [json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()]
    if name.startswith("malformed-") or name == "claude-malformed-complete":
        manifests = list((state / "user-config/stackpanel/setup").glob("*.json"))
        assert len(manifests) == 1
        saved = json.loads(manifests[0].read_text())
        if name == "malformed-permanent":
            assert saved["pendingReply"]["message"] == (state / "valid-reply").read_text()[:-2]
            assert "after one formatting retry" in result.stderr
            (state / "retry").touch()
            retry = subprocess.run(arguments, cwd=root, env=env, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, text=True, timeout=30)
            assert retry.returncode == 0, retry.stdout + retry.stderr
            saved = json.loads(manifests[0].read_text())
            calls = [json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()]
        assert saved["stage"] == "complete" and not saved.get("pendingReply"), saved["stage"]
        phases = [call["phase"] for call in calls if call["tool"] == provider]
        expected = {
            "malformed-plan": ["inspection", "formatting", "setup"],
            "malformed-complete": ["inspection", "setup", "formatting"],
            "claude-malformed-complete": ["inspection", "setup", "formatting"],
            "malformed-repair": ["inspection", "setup", "repair", "formatting"],
            "malformed-permanent": ["inspection", "formatting", "formatting", "setup"],
        }[name]
        assert phases == expected, phases
        expected_verifications = 2 if name == "malformed-repair" else 1
        assert sum(bool(call.get("lock")) for call in calls) == expected_verifications
        assert sum(bool(call.get("develop")) for call in calls) == expected_verifications
        assert git("diff", "--cached", "--", "unrelated.txt") == staged
        assert git("diff", "--", "unrelated.txt") == unstaged
        print("PASS: " + name + " (read-only format recovery, no repeated edits, nix develop verification)")
        continue
    if name.startswith("resume-"):
        root = Path((state / "target-root").read_text())
        manifests = list((state / "user-config/stackpanel/setup").glob("*.json"))
        manifests = [path for path in manifests if not path.name.startswith("tmp-")]
        assert len(manifests) == 1, manifests
        manifest_path = manifests[0]
        saved = json.loads(manifest_path.read_text())
        assert saved["root"] == str(root)
        assert saved["stage"] == {"resume-agent": "apply", "resume-new": "apply", "resume-tmp": "apply",
                                  "resume-inspection": "inspection", "resume-verify": "verify",
                                  "resume-kill": "verify", "resume-repair": "repair",
                                  "resume-user-fix": "repair", "resume-complete": "complete"}[name], saved["stage"]
        if name not in ("resume-kill", "resume-complete"):
            assert "Rerun the same" in result.stderr, result.stderr
        if name in ("resume-repair", "resume-user-fix"):
            assert "repository onboarding failed after one repair attempt" in result.stderr, result.stderr
        if name in ("resume-inspection", "resume-new", "resume-tmp"):
            assert saved["request"]["answers"] == [{"id": "language", "values": ["Python"]}]
            assert len(saved["conversation"]) == 1
        initial_log = (state / "agent.jsonl").read_bytes() if name == "resume-agent" else None
        phases_before = [call["phase"] for call in calls if call["tool"] == provider]
        develops_before = sum(bool(call.get("develop")) for call in calls)
        if name in ("resume-repair", "resume-new", "resume-inspection"):
            # Older manifests predate schema context. Upgrade without restarting
            # inspection, repeating answers or replacing the accepted plan.
            brief = json.loads(saved["request"]["context"])
            del brief["optionSchema"]
            saved["request"]["context"] = json.dumps(brief)
            manifest_path.write_text(json.dumps(saved))
        if name == "resume-agent":
            # Older versions recorded Git guards, including violations that blocked resume.
            saved["git"] = saved["gitViolation"] = {"root": str(root), "head": "0" * 40, "index": {}}
            manifest_path.write_text(json.dumps(saved))
        if name in ("resume-verify", "resume-kill"):
            assert_intent_to_add(".stack/onboarded.nix")
        (state / "retry").touch()
        if name == "resume-user-fix":
            (root / ".stack/config.nix").write_text("{ enable = true; apps.web = {}; }\n")
        if name in ("resume-verify", "resume-kill", "resume-user-fix", "resume-complete"):
            env["AGENT_SETUP_TEST_DISABLE_AGENT"] = "1"
        # Omitted configuration flags inherit the original selection.
        retry_args = [arg for arg in arguments if arg != "github:fixture/stackpanel" and arg != "--flake"]
        retry = subprocess.run(retry_args, cwd=invocation_dir, env=env,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=30)
        assert retry.returncode == 0, name + " retry failed:\n" + retry.stdout + retry.stderr
        assert "Resuming " in retry.stderr
        assert "Repository · nix develop succeeded" in retry.stderr
        if name == "resume-agent":
            assert (state / "agent.jsonl").read_bytes() == initial_log
            assert len(list(state.glob("agent.jsonl.resume-*.jsonl"))) == 1
        completed = json.loads(manifest_path.read_text())
        assert completed["stage"] == "complete", completed["stage"]
        assert completed["root"] == str(root)
        assert not completed.get("lastError")
        assert not completed.get("verificationFailure")
        assert "git" not in completed and "gitViolation" not in completed
        calls = [json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()]
        phases = [call["phase"] for call in calls if call["tool"] == provider]
        develops_after = sum(bool(call.get("develop")) for call in calls)
        if name in ("resume-verify", "resume-kill", "resume-user-fix", "resume-complete"):
            assert phases == phases_before, "agent ran again after completing generation"
            assert develops_after == develops_before + 1
        elif name == "resume-repair":
            assert phases == phases_before + ["repair"], phases
            assert develops_after == develops_before + 2
            assert completed["plan"]["expectations"] == saved["plan"]["expectations"]
        elif name == "resume-inspection":
            assert phases == phases_before + ["inspection", "setup"], phases
            assert len(completed["conversation"]) == 1, "answered question was repeated"
            assert develops_after == develops_before + 1
        else:
            assert phases == phases_before + ["setup"], phases
            assert develops_after == develops_before + 1
        if name == "resume-tmp":
            assert retry.stdout.strip() == str(root), retry.stdout
            shutil.rmtree(root)
        elif name != "resume-new":
            assert git("diff", "--cached", "--", "unrelated.txt") == staged
            assert git("diff", "--", "unrelated.txt") == unstaged
        if name == "resume-complete":
            # A Pi-backed session can verify current files without provider
            # credentials, just like the CLI backends. Verification never calls Pi.
            completed["agent"] = "pi"
            completed["options"]["agentModel"] = "openai/gpt-5"
            completed["pi"] = {"model": "openai/gpt-5"}
            manifest_path.write_text(json.dumps(completed))
            pi_env = dict(env, OPENAI_API_KEY="", ANTHROPIC_API_KEY="")
            pi_args = ["--experimental-agent=pi" if arg.startswith("--experimental-agent=") else arg
                       for arg in retry_args]
            pi_retry = subprocess.run(pi_args, cwd=invocation_dir, env=pi_env,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=30)
            assert pi_retry.returncode == 0, pi_retry.stdout + pi_retry.stderr
            calls = [json.loads(line) for line in (state / "calls.jsonl").read_text().splitlines()]
            assert sum(bool(call.get("develop")) for call in calls) == develops_after + 1
            print("PASS: pi-verification-resume (nix develop verification, no API key or coding agent)")
        print("PASS: " + name + " (separate-process retry, saved choices, nix develop verification)")
        continue
    if provider == "claude":
        assert "Warning: Claude read permission denied: Glob" in result.stderr
    expected_locks = 1 if name in ("dirty-repository", "new-repository") else 2
    assert sum(bool(call.get("lock")) for call in calls) == expected_locks
    assert_intent_to_add(".stack/onboarded.nix")
    if name == "new-repository":
        for path in ("app.py", "helpers.py", "flake.lock"):
            assert_intent_to_add(path)
        assert [call["phase"] for call in calls if call["tool"] == provider] == ["inspection", "inspection", "setup"]
        assert sum(bool(call.get("develop")) for call in calls) == 1
        assert "Repository · nix develop succeeded" in result.stderr
        assert "turn.completed" not in result.stderr and "item.completed" not in result.stderr
        print("PASS: new-repository (question round, empty target, no file/command expectations, nix develop verification)")
        continue
    assert (root / ".stack/onboarded.nix").is_file()
    if name == "dirty-repository":
        assert [call["phase"] for call in calls if call["tool"] == provider] == ["inspection", "setup"]
        assert sum(bool(call.get("develop")) for call in calls) == 1
        assert git("rev-parse", "HEAD^") == original_head
        assert git("show", ":unrelated.txt") == b"staged change\nunstaged change\nagent staged edit\n"
        assert (root / "unrelated.txt").read_text() == "staged change\nunstaged change\nagent staged edit\nagent unstaged edit\n"
        print("PASS: dirty-repository (HEAD, index and worktree changes did not block verification)")
        continue
    assert git("diff", "--cached", "--", "unrelated.txt") == staged
    if name == "lock-failure":
        assert [call["phase"] for call in calls if call["tool"] == provider] == ["inspection", "setup", "repair"]
        assert sum(bool(call.get("develop")) for call in calls) == 0, "devshell entered despite failed locking"
        assert "repository onboarding failed after one repair attempt" in result.stderr
        assert "flake locking failed" in result.stderr
        assert git("diff", "--", "unrelated.txt") == unstaged
        print("PASS: lock-failure (intent-to-add retained after nonzero exit)")
        continue
    if name == "lock-repair":
        assert [call["phase"] for call in calls if call["tool"] == provider] == ["inspection", "setup", "repair"]
        assert sum(bool(call.get("develop")) for call in calls) == 1, "devshell entered before the lock was repaired"
        assert "Repository · nix develop succeeded" in result.stderr
        print("PASS: lock-repair (host Nix lock error reached the single repair attempt)")
        continue

    assert [call["phase"] for call in calls if call["tool"] == provider] == ["inspection", "setup", "repair"]
    assert sum(bool(call.get("develop")) for call in calls) == 2
    if expected_success:
        assert "Repository · nix develop succeeded" in result.stderr
    else:
        assert "repository onboarding failed after one repair attempt" in result.stderr
        assert "nix develop failed" in result.stderr
        assert "fixture devshell evaluation failed: missing apps.web" in result.stderr
        manifests = [p for p in (state / "user-config/stackpanel/setup").glob("*.json") if not p.name.startswith("tmp-")]
        saved = json.loads(manifests[0].read_text())
        assert saved["stage"] == "repair"
        assert "nix develop failed" in saved["verificationFailure"]
    assert git("diff", "--cached", "--", "unrelated.txt") == staged
    assert git("diff", "--", "unrelated.txt") == unstaged
    assert (root / "flake.nix").read_bytes() == original_flake
    assert (root / "flake.lock").read_bytes() == original_lock
    print("PASS: " + name + " (nix develop verification, single repair loop, existing Git changes preserved)")
PY
