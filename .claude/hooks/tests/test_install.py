"""install.py: registers zekra_hooks.py for Claude Code and Codex, and takes it out again.

Every test gets its own temp HOME and an explicit environment (the installer takes `env`), so
nothing here can touch the developer's real ~/.claude or ~/.codex.
"""
import ast
import importlib.util
import io
import json
import os
import shlex
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest

import support
from support import FakeZekra, mem

_spec = importlib.util.spec_from_file_location("zekra_install", support.INSTALL_PATH)
inst = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(inst)

BACKUP = ".zekra-backup"
CLAUDE_EVENTS = {"SessionStart": ("session-start", 8), "UserPromptSubmit": ("prompt", 5),
                 "PostToolUseFailure": ("tool-failure", 3), "Stop": ("stop", 8), "SessionEnd": ("session-end", 3)}
CODEX_EVENTS = {"SessionStart": ("session-start", 8), "UserPromptSubmit": ("prompt", 5),
                "PostToolUse": ("tool-result", 3), "Stop": ("stop", 8)}
WORTHY = "We decided to use the outbox pattern instead of dual writes because it keeps the retain atomic."


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="zinst-")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.home = os.path.join(self.tmp, "home")
        self.bin = os.path.join(self.tmp, "bin")            # an empty PATH: no real claude or codex is "found"
        os.makedirs(self.home)
        os.makedirs(self.bin)
        self.env = {"HOME": self.home, "PATH": self.bin}
        self.claude = os.path.join(self.home, ".claude", "settings.json")
        self.codex = os.path.join(self.home, ".codex", "hooks.json")
        self.runtime = os.path.join(self.home, ".zekra", "hooks", "zekra_hooks.py")

    # -- helpers
    def run_install(self, *argv, **env):
        e = dict(self.env)
        e.update(env)
        out = io.StringIO()
        rc = inst.main(list(argv), env=e, out=out)
        return rc, out.getvalue()

    def put_bytes(self, path, raw):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "wb") as fh:
            fh.write(raw)

    def put(self, path, data):
        self.put_bytes(path, (json.dumps(data, indent=2) + "\n").encode("utf-8"))

    def bytes_of(self, path):
        with open(path, "rb") as fh:
            return fh.read()

    def read(self, path):
        return self.bytes_of(path).decode("utf-8")

    def load(self, path):
        return json.loads(self.read(path))

    def commands(self, data, event):
        return [h["command"] for e in data["hooks"][event] for h in e["hooks"]]

    def pristine(self):
        return sorted([self.home, self.bin])

    def tree(self):
        found = []
        for root, dirs, files in os.walk(self.tmp):
            found.extend(os.path.join(root, n) for n in dirs + files)
        return sorted(found)


# ---------------------------------------------------------------------------------- Claude Code


class ClaudeInstallTests(Base):
    def test_fresh_install(self):
        rc, out = self.run_install("--agent", "claude", ZEKRA_TOKEN="tok-secret-0123456789")
        self.assertEqual(rc, 0, out)
        data = self.load(self.claude)
        self.assertEqual(sorted(data["hooks"]), sorted(CLAUDE_EVENTS))
        for event, (name, timeout) in CLAUDE_EVENTS.items():
            (entry,) = data["hooks"][event]
            (handler,) = entry["hooks"]
            self.assertEqual((handler["type"], handler["timeout"]), ("command", timeout), event)
            self.assertEqual(shlex.split(handler["command"]), ["python3", self.runtime, name, "--agent", "claude-code"])
            self.assertNotIn("matcher", entry)
        self.assertEqual(self.bytes_of(self.runtime), self.bytes_of(support.HOOK_PATH))
        self.assertFalse(os.path.exists(self.claude + BACKUP))          # nothing to back up
        self.assertEqual(stat.S_IMODE(os.stat(self.claude).st_mode), 0o600)
        self.assertNotIn("tok-secret", self.read(self.claude))          # a token never lands in a config file
        self.assertFalse(os.path.exists(self.codex))
        self.assertIn("new session", out)
        self.assertNotIn("trust", out)

    def test_other_settings_and_hooks_are_left_alone(self):
        before = {"model": "opus", "env": {"A": "1"}, "permissions": {"allow": ["Bash(ls)"]},
                  "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "echo done"}]}],
                            "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "check.sh"}]}]}}
        self.put(self.claude, before)
        self.assertEqual(self.run_install("--agent", "claude")[0], 0)
        after = self.load(self.claude)
        self.assertEqual(list(after)[:4], ["model", "env", "permissions", "hooks"])
        for key in ("model", "env", "permissions"):
            self.assertEqual(after[key], before[key])
        self.assertEqual(after["hooks"]["PreToolUse"], before["hooks"]["PreToolUse"])
        self.assertEqual(after["hooks"]["Stop"][0], before["hooks"]["Stop"][0])      # theirs first, ours after
        self.assertEqual(len(after["hooks"]["Stop"]), 2)
        self.assertIn("zekra_hooks.py", after["hooks"]["Stop"][1]["hooks"][0]["command"])

    def test_a_second_run_changes_nothing(self):
        self.put(self.claude, {"model": "opus"})
        self.run_install("--agent", "claude")
        first = [self.bytes_of(p) for p in (self.claude, self.runtime, self.claude + BACKUP)]
        stamp = os.stat(self.claude).st_mtime_ns
        rc, out = self.run_install("--agent", "claude")
        self.assertEqual(rc, 0)
        self.assertEqual([self.bytes_of(p) for p in (self.claude, self.runtime, self.claude + BACKUP)], first)
        self.assertEqual(os.stat(self.claude).st_mtime_ns, stamp)       # not even rewritten
        self.assertIn("already up to date", out)

    def test_the_original_is_kept_once(self):
        original = '{\n    "model": "opus"   \n}\n'                     # odd formatting on purpose: the bytes must survive
        self.put_bytes(self.claude, original.encode("utf-8"))
        self.run_install("--agent", "claude")
        self.assertEqual(self.read(self.claude + BACKUP), original)
        data = self.load(self.claude)
        data["theme"] = "dark"
        self.put(self.claude, data)
        self.run_install("--agent", "claude", "--runtime-dir", os.path.join(self.tmp, "elsewhere"))
        self.assertEqual(self.read(self.claude + BACKUP), original)     # never overwritten by a later run

    def test_a_new_runtime_dir_updates_the_entries_in_place(self):
        self.put(self.claude, {"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "echo first"}]}]}})
        self.run_install("--agent", "claude")
        other = os.path.join(self.tmp, "other")
        self.run_install("--agent", "claude", "--runtime-dir", other)
        data = self.load(self.claude)
        for event in CLAUDE_EVENTS:
            ours = [c for c in self.commands(data, event) if "zekra_hooks.py" in c]
            self.assertEqual(len(ours), 1, event)
            self.assertIn(other, ours[0])
        self.assertEqual(self.commands(data, "Stop")[0], "echo first")  # theirs still first

    def test_the_old_capture_mode_entry_is_replaced(self):
        legacy = {"hooks": [{"type": "command", "command": "python3 /repo/.claude/hooks/capture-mode.py"}]}
        theirs = {"hooks": [{"type": "command", "command": "notify-send done"}]}
        self.put(self.claude, {"hooks": {"Stop": [legacy, theirs]}})
        self.run_install("--agent", "claude")
        cmds = self.commands(self.load(self.claude), "Stop")
        self.assertEqual(len(cmds), 2)
        self.assertIn("zekra_hooks.py", cmds[0])                        # it takes the old entry's place
        self.assertEqual(cmds[1], "notify-send done")

    def test_a_handler_of_the_user_in_the_same_entry_survives(self):
        shared = {"hooks": [{"type": "command", "command": "python3 /old/zekra_hooks.py stop"},
                            {"type": "command", "command": "my-own-hook"}]}
        self.put(self.claude, {"hooks": {"Stop": [shared]}})
        self.run_install("--agent", "claude")
        cmds = self.commands(self.load(self.claude), "Stop")
        self.assertIn("my-own-hook", cmds)
        self.assertEqual(sum("zekra_hooks.py" in c for c in cmds), 1)

    def test_an_empty_file_and_a_bom_are_fine(self):
        self.put_bytes(self.claude, b"  \n")
        self.assertEqual(self.run_install("--agent", "claude")[0], 0)
        self.assertEqual(sorted(self.load(self.claude)["hooks"]), sorted(CLAUDE_EVENTS))
        os.unlink(self.claude)
        os.unlink(self.claude + BACKUP)
        self.put_bytes(self.claude, b'\xef\xbb\xbf{"model": "opus"}')
        self.assertEqual(self.run_install("--agent", "claude")[0], 0)
        self.assertEqual(self.load(self.claude)["model"], "opus")

    def test_a_symlinked_file_is_written_through(self):
        real = os.path.join(self.tmp, "dotfiles", "claude-settings.json")
        self.put(real, {"model": "opus"})
        os.makedirs(os.path.dirname(self.claude))
        os.symlink(real, self.claude)
        self.assertEqual(self.run_install("--agent", "claude")[0], 0)
        self.assertTrue(os.path.islink(self.claude))
        self.assertEqual(os.readlink(self.claude), real)
        self.assertIn("hooks", self.load(real))
        self.assertTrue(os.path.exists(self.claude + BACKUP))

    def test_an_existing_mode_is_kept(self):
        self.put(self.claude, {})
        os.chmod(self.claude, 0o640)
        self.run_install("--agent", "claude")
        self.assertEqual(stat.S_IMODE(os.stat(self.claude).st_mode), 0o640)

    def test_claude_config_dir_is_honoured(self):
        cc = os.path.join(self.tmp, "cc")
        self.assertEqual(self.run_install("--agent", "claude", CLAUDE_CONFIG_DIR=cc)[0], 0)
        self.assertTrue(os.path.exists(os.path.join(cc, "settings.json")))
        self.assertFalse(os.path.exists(self.claude))

    def test_paths_with_spaces_are_quoted(self):
        rd = os.path.join(self.tmp, "dir with space")
        self.run_install("--agent", "claude", "--runtime-dir", rd, "--python", "/opt/my python/bin/python3")
        cmd = self.commands(self.load(self.claude), "Stop")[0]
        parts = shlex.split(cmd)
        self.assertEqual(parts[:2], ["/opt/my python/bin/python3", os.path.join(rd, "zekra_hooks.py")])
        self.assertTrue(os.path.exists(os.path.join(rd, "zekra_hooks.py")))

    def test_warnings(self):
        self.put(self.claude, {"disableAllHooks": True, "hooks": {"SessionStart": [
            {"hooks": [{"type": "command", "command": "zekra hook rules"}]}]}})
        rc, out = self.run_install("--agent", "claude")
        self.assertEqual(rc, 0)
        self.assertIn("disableAllHooks", out)
        self.assertIn("zekra hook", out)
        self.assertIn("SessionStart", out)

    def test_a_foreign_file_at_the_runtime_path_is_not_overwritten(self):
        self.put_bytes(self.runtime, b"print('mine')\n")
        rc, out = self.run_install("--agent", "claude")
        self.assertEqual(rc, 2)
        self.assertEqual(self.bytes_of(self.runtime), b"print('mine')\n")
        self.assertFalse(os.path.exists(self.claude))
        self.assertIn(self.runtime, out)

    def test_an_older_copy_is_replaced(self):
        self.put_bytes(self.runtime, b'"""Zekra agent hooks: an older version."""\n__version__ = "0.1.0"\n')
        self.assertEqual(self.run_install("--agent", "claude")[0], 0)
        self.assertEqual(self.bytes_of(self.runtime), self.bytes_of(support.HOOK_PATH))


# ---------------------------------------------------------------------------------- Codex


class CodexInstallTests(Base):
    def test_fresh_install(self):
        rc, out = self.run_install("--agent", "codex")
        self.assertEqual(rc, 0, out)
        data = self.load(self.codex)
        self.assertEqual(sorted(data["hooks"]), sorted(CODEX_EVENTS))
        for event, (name, timeout) in CODEX_EVENTS.items():
            (entry,) = data["hooks"][event]
            (handler,) = entry["hooks"]
            self.assertEqual(handler["timeout"], timeout)
            self.assertEqual(shlex.split(handler["command"]), ["python3", self.runtime, name, "--agent", "codex"])
        self.assertEqual(data["hooks"]["PostToolUse"][0]["matcher"], "Bash")
        self.assertNotIn("SessionEnd", data["hooks"])
        self.assertNotIn("PostToolUseFailure", data["hooks"])
        self.assertFalse(os.path.exists(self.claude))
        self.assertIn("/hooks", out)                                    # the trust step
        self.assertNotIn("new session", out)

    def test_codex_home_is_honoured(self):
        ch = os.path.join(self.tmp, "codex-home")
        self.assertEqual(self.run_install("--agent", "codex", CODEX_HOME=ch)[0], 0)
        self.assertTrue(os.path.exists(os.path.join(ch, "hooks.json")))
        self.assertFalse(os.path.exists(self.codex))

    def test_both_agents_share_one_script(self):
        self.run_install("--agent", "claude")
        self.run_install("--agent", "codex")
        self.assertTrue(os.path.exists(self.runtime))
        self.assertIn(self.runtime, self.commands(self.load(self.claude), "Stop")[0])
        self.assertIn(self.runtime, self.commands(self.load(self.codex), "Stop")[0])


# ---------------------------------------------------------------------------------- which agents


class DetectionTests(Base):
    def test_nothing_found(self):
        rc, out = self.run_install()
        self.assertEqual(rc, 1)
        self.assertIn("--agent", out)
        self.assertEqual(self.tree(), self.pristine())

    def test_only_claude_found(self):
        os.makedirs(os.path.dirname(self.claude))
        self.assertEqual(self.run_install()[0], 0)
        self.assertTrue(os.path.exists(self.claude))
        self.assertFalse(os.path.exists(os.path.dirname(self.codex)))

    def test_both_found(self):
        os.makedirs(os.path.dirname(self.claude))
        os.makedirs(os.path.dirname(self.codex))
        self.assertEqual(self.run_install()[0], 0)
        self.assertTrue(os.path.exists(self.claude) and os.path.exists(self.codex))

    def test_found_by_the_binary_on_the_path(self):
        exe = os.path.join(self.bin, "codex")
        self.put_bytes(exe, b"#!/bin/sh\n")
        os.chmod(exe, 0o755)
        self.assertEqual(self.run_install()[0], 0)
        self.assertTrue(os.path.exists(self.codex))
        self.assertFalse(os.path.exists(self.claude))


# ---------------------------------------------------------------------------------- dry run, refusals


class DryRunTests(Base):
    def test_nothing_is_written(self):
        self.put(self.claude, {"model": "opus"})
        before = self.bytes_of(self.claude)
        rc, out = self.run_install("--agent", "claude", "--dry-run")
        self.assertEqual(rc, 0)
        self.assertIn("Dry run", out)
        self.assertIn("zekra_hooks.py", out)                            # the diff shows what would be added
        self.assertEqual(self.bytes_of(self.claude), before)
        self.assertFalse(os.path.exists(self.runtime))
        self.assertFalse(os.path.exists(self.claude + BACKUP))

    def test_a_fresh_home_stays_as_it_was(self):
        os.makedirs(os.path.dirname(self.claude))
        os.makedirs(os.path.dirname(self.codex))
        before = self.tree()
        self.assertEqual(self.run_install("--dry-run")[0], 0)
        self.assertEqual(self.tree(), before)

    def test_up_to_date_says_so(self):
        self.run_install("--agent", "claude")
        rc, out = self.run_install("--agent", "claude", "--dry-run")
        self.assertEqual(rc, 0)
        self.assertIn("Already up to date", out)


class RefusalTests(Base):
    BAD = {"not json": b"{not json", "a list": b"[1, 2]", "hooks is a list": b'{"hooks": []}',
           "event is an object": b'{"hooks": {"Stop": {}}}', "entry is a string": b'{"hooks": {"Stop": ["x"]}}',
           "entry hooks is a string": b'{"hooks": {"Stop": [{"hooks": "x"}]}}', "not utf-8": b"\xff\xfe{"}

    def test_a_file_it_does_not_understand_is_never_touched(self):
        for name, raw in self.BAD.items():
            with self.subTest(name):
                self.put_bytes(self.claude, raw)
                rc, out = self.run_install("--agent", "claude")
                self.assertEqual(rc, 2, out)
                self.assertEqual(self.bytes_of(self.claude), raw)
                self.assertIn(self.claude, out)
                self.assertFalse(os.path.exists(self.runtime))
                self.assertFalse(os.path.exists(self.claude + BACKUP))

    def test_uninstall_refuses_the_same_files(self):
        self.put_bytes(self.claude, b"{not json")
        rc, _ = self.run_install("--agent", "claude", "--uninstall")
        self.assertEqual(rc, 2)
        self.assertEqual(self.bytes_of(self.claude), b"{not json")

    def test_all_or_nothing_across_agents(self):
        self.put_bytes(self.claude, b"{not json")
        os.makedirs(os.path.dirname(self.codex))
        rc, _ = self.run_install()
        self.assertEqual(rc, 2)
        self.assertFalse(os.path.exists(self.codex))                    # the healthy one was not done either
        self.assertFalse(os.path.exists(self.runtime))


# ---------------------------------------------------------------------------------- uninstall


class UninstallTests(Base):
    def test_back_to_nothing_when_the_installer_made_the_files(self):
        self.run_install("--agent", "claude")
        self.run_install("--agent", "codex")
        rc, out = self.run_install("--agent", "claude", "--uninstall")
        self.assertEqual(rc, 0, out)
        self.assertFalse(os.path.exists(self.claude))
        self.assertTrue(os.path.exists(self.codex))
        self.assertTrue(os.path.exists(self.runtime))                   # Codex still uses it
        self.assertIn("another agent", out)
        self.assertEqual(self.run_install("--agent", "codex", "--uninstall")[0], 0)
        self.assertFalse(os.path.exists(self.codex))
        self.assertFalse(os.path.exists(self.runtime))
        self.assertFalse(os.path.exists(os.path.dirname(self.runtime)))

    def test_only_our_entries_go(self):
        before = {"model": "opus",
                  "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "echo done"}]}],
                            "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "check.sh"}]}]}}
        self.put(self.claude, before)
        self.run_install("--agent", "claude")
        rc, _ = self.run_install("--agent", "claude", "--uninstall")
        self.assertEqual(rc, 0)
        self.assertEqual(self.load(self.claude), before)
        self.assertTrue(os.path.exists(self.claude + BACKUP))           # the user's original stays where it is

    def test_the_file_stays_when_it_existed_before(self):
        self.put(self.claude, {})
        self.run_install("--agent", "claude")
        self.run_install("--agent", "claude", "--uninstall")
        self.assertEqual(self.load(self.claude), {})

    def test_the_old_capture_mode_entry_is_not_ours_to_remove(self):
        legacy = {"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "python3 /r/capture-mode.py"}]}]}}
        self.put(self.claude, legacy)
        before = self.bytes_of(self.claude)
        rc, out = self.run_install("--agent", "claude", "--uninstall")
        self.assertEqual(rc, 0)
        self.assertEqual(self.bytes_of(self.claude), before)
        self.assertIn("no Zekra hooks", out)

    def test_uninstall_with_nothing_installed(self):
        rc, out = self.run_install("--agent", "all", "--uninstall")
        self.assertEqual(rc, 1)                                         # no agent found, nothing to do
        self.assertEqual(self.tree(), self.pristine())
        rc, out = self.run_install("--agent", "claude", "--uninstall")
        self.assertEqual(rc, 0)
        self.assertIn("does not exist", out)
        self.assertFalse(os.path.exists(self.claude))

    def test_dry_run_removes_nothing(self):
        self.run_install("--agent", "claude")
        before = [self.bytes_of(self.claude), self.bytes_of(self.runtime)]
        rc, out = self.run_install("--agent", "claude", "--uninstall", "--dry-run")
        self.assertEqual(rc, 0)
        self.assertIn("Dry run", out)
        self.assertEqual([self.bytes_of(self.claude), self.bytes_of(self.runtime)], before)

    def test_an_edited_script_is_left_in_place(self):
        self.run_install("--agent", "claude")
        with open(self.runtime, "ab") as fh:
            fh.write(b"\n# my change\n")
        rc, out = self.run_install("--agent", "claude", "--uninstall")
        self.assertEqual(rc, 0)
        self.assertTrue(os.path.exists(self.runtime))
        self.assertIn("differs", out)

    def test_a_custom_runtime_dir_is_found_from_the_entries(self):
        rd = os.path.join(self.tmp, "my hooks")
        self.run_install("--agent", "claude", "--runtime-dir", rd)
        self.assertEqual(self.run_install("--agent", "claude", "--uninstall")[0], 0)
        self.assertFalse(os.path.exists(os.path.join(rd, "zekra_hooks.py")))
        self.assertFalse(os.path.exists(rd))

    def test_the_state_folder_keeps_its_directory(self):
        self.run_install("--agent", "claude")
        state = os.path.join(os.path.dirname(self.runtime), "state")
        os.makedirs(state)
        self.run_install("--agent", "claude", "--uninstall")
        self.assertFalse(os.path.exists(self.runtime))
        self.assertTrue(os.path.isdir(state))


# ---------------------------------------------------------------------------------- the real thing


class EndToEndTests(Base):
    """What is registered really runs, the way the agent runs it: through a shell, JSON on stdin."""

    def setUp(self):
        super().setUp()
        self.srv = FakeZekra()
        self.srv.start()
        self.addCleanup(self.srv.stop)

    def run_command(self, command, payload, **extra):
        env = {"HOME": self.home, "PATH": os.environ.get("PATH", ""), "ZEKRA_API_URL": self.srv.url,
               "ZEKRA_TOKEN": "tok-test-0123456789", "ZEKRA_NAMESPACE": "proj",
               "ZEKRA_HOOK_STATE_DIR": os.path.join(self.tmp, "state"), "ZEKRA_HOOK_SYNC": "1"}
        env.update(extra)
        return subprocess.run(command, shell=True, input=json.dumps(payload).encode("utf-8"), env=env,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30)

    def test_the_session_start_command_injects_a_briefing(self):
        self.run_install("--agent", "claude", "--runtime-dir", os.path.join(self.tmp, "run dir"))
        command = self.commands(self.load(self.claude), "SessionStart")[0]
        self.srv.recall_results = [mem("m1", "Deploys go through staging first.")]
        r = self.run_command(command, {"session_id": "s1", "cwd": "/w/proj", "source": "startup"})
        self.assertEqual(r.returncode, 0, r.stderr)
        ctx = json.loads(r.stdout.decode("utf-8"))["hookSpecificOutput"]["additionalContext"]
        self.assertIn("Deploys go through staging first.", ctx)

    def test_the_stop_commands_retain_with_the_right_label(self):
        for agent, kind in (("claude", "claude_code"), ("codex", "codex")):
            with self.subTest(agent):
                self.srv.requests.clear()
                self.run_install("--agent", agent)
                path = self.claude if agent == "claude" else self.codex
                command = self.commands(self.load(path), "Stop")[0]
                r = self.run_command(command, {"session_id": "s-" + agent, "cwd": "/w/proj",
                                               "last_assistant_message": WORTHY}, ZEKRA_CAPTURE="1")
                self.assertEqual(r.returncode, 0, r.stderr)
                (call,) = self.srv.calls("/api/brain/retain")
                self.assertEqual(call["body"]["sourceKind"], kind)

    def test_the_runtime_copy_reports_its_version(self):
        self.run_install("--agent", "claude")
        r = subprocess.run([sys.executable, self.runtime, "--version"], stdout=subprocess.PIPE, timeout=30)
        self.assertEqual(r.returncode, 0)
        self.assertEqual(r.stdout.decode("utf-8").strip(), support.zekra_hooks.__version__)


class CliTests(Base):
    def run_cli(self, *argv):
        return subprocess.run([sys.executable, support.INSTALL_PATH] + list(argv), env=dict(self.env),
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30)

    def test_help(self):
        r = self.run_cli("--help")
        self.assertEqual(r.returncode, 0)
        self.assertIn("--uninstall", r.stdout.decode("utf-8"))

    def test_a_bad_agent_is_a_usage_error(self):
        self.assertEqual(self.run_cli("--agent", "nope").returncode, 2)

    def test_dry_run_as_a_process(self):
        r = self.run_cli("--agent", "claude", "--dry-run")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.tree(), self.pristine())


# ---------------------------------------------------------------------------------- the sources


class SourceTests(unittest.TestCase):
    PATHS = (support.INSTALL_PATH, support.HOOK_PATH, support.SHIM_PATH)

    def test_they_parse_as_python_3_8_and_use_no_newer_helpers(self):
        for path in self.PATHS:
            with open(path, encoding="utf-8") as fh:
                src = fh.read()
            ast.parse(src, filename=path, feature_version=(3, 8))
            for newer in (".removeprefix(", ".removesuffix(", "zip(strict"):
                self.assertNotIn(newer, src, path)

    def test_the_installer_uses_only_the_standard_library(self):
        with open(support.INSTALL_PATH, encoding="utf-8") as fh:
            tree = ast.parse(fh.read())
        mods = set()
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                mods.update(a.name.split(".")[0] for a in node.names)
            elif isinstance(node, ast.ImportFrom) and node.level == 0:
                mods.add((node.module or "").split(".")[0])
        allowed = {"argparse", "difflib", "json", "os", "shlex", "shutil", "sys", "tempfile"}
        self.assertEqual(mods - allowed, set())


if __name__ == "__main__":
    unittest.main()
