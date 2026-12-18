#!/usr/bin/env python3
"""Install (or remove) the Zekra agent hooks for Claude Code and Codex.

    python3 .claude/hooks/install.py                   # every agent found on this machine
    python3 .claude/hooks/install.py --agent claude    # Claude Code only (or: codex)
    python3 .claude/hooks/install.py --dry-run         # show what would change, write nothing
    python3 .claude/hooks/install.py --uninstall       # take the Zekra entries out again

User scope. It does two things:

  1. copies zekra_hooks.py to ~/.zekra/hooks/ (--runtime-dir to change it), so the agent's
     config never points into a checkout that moves or gets deleted;
  2. registers that copy for the events below in ~/.claude/settings.json (CLAUDE_CONFIG_DIR is
     honoured) and/or ~/.codex/hooks.json (CODEX_HOME is honoured).

It only ever touches entries whose command runs zekra_hooks.py (plus the old capture-mode.py
Stop entry, which it replaces because the new Stop hook does the same job). Every other key and
hook in those files stays exactly as it was. The first time it changes a file it keeps the
original next to it as <file>.zekra-backup. A file that is not valid JSON is never touched. It
writes no token: the hooks read ZEKRA_API_URL / ZEKRA_TOKEN from the environment or from
~/.zekra/config.json when they run.

Standard library only; Python 3.8 or newer; POSIX (Linux, macOS).
"""
import argparse
import difflib
import json
import os
import shlex
import shutil
import sys
import tempfile

HOOK_FILE = "zekra_hooks.py"
LEGACY_FILE = "capture-mode.py"
BACKUP_SUFFIX = ".zekra-backup"
MARKER = "Zekra agent hooks"          # first lines of zekra_hooks.py: tells our copy from a stranger's file

# (event key in the agent's config, event name of zekra_hooks.py, timeout in seconds, matcher or None)
CLAUDE_EVENTS = (
    ("SessionStart", "session-start", 8, None),
    ("UserPromptSubmit", "prompt", 5, None),
    ("PostToolUseFailure", "tool-failure", 3, None),
    ("Stop", "stop", 8, None),
    ("SessionEnd", "session-end", 3, None),
)
# Codex has no PostToolUseFailure and no SessionEnd: tool results carry the failures, Stop is the last word.
CODEX_EVENTS = (
    ("SessionStart", "session-start", 8, None),
    ("UserPromptSubmit", "prompt", 5, None),
    ("PostToolUse", "tool-result", 3, "Bash"),
    ("Stop", "stop", 8, None),
)
AGENTS = {
    "claude": {"label": "Claude Code", "id": "claude-code", "events": CLAUDE_EVENTS},
    "codex": {"label": "Codex", "id": "codex", "events": CODEX_EVENTS},
}


class Refused(Exception):
    """Something we will not touch, or cannot read. Nothing has been written when this is raised."""


# ------------------------------------------------------------------------------ paths


def home_of(env):
    return env.get("HOME") or os.path.expanduser("~")


def config_path(agent, env):
    if agent == "claude":
        return os.path.join(env.get("CLAUDE_CONFIG_DIR") or os.path.join(home_of(env), ".claude"), "settings.json")
    return os.path.join(env.get("CODEX_HOME") or os.path.join(home_of(env), ".codex"), "hooks.json")


def detected(agent, env):
    if os.path.isdir(os.path.dirname(config_path(agent, env))):
        return True
    return shutil.which("claude" if agent == "claude" else "codex", path=env.get("PATH")) is not None


def real(path):
    """Write through a symlink (dotfile managers), not over it."""
    return os.path.realpath(path)


# ------------------------------------------------------------------------------ JSON files


def read_text(path):
    try:
        with open(real(path), "rb") as fh:
            return fh.read().decode("utf-8-sig")
    except FileNotFoundError:
        return None
    except (OSError, UnicodeDecodeError) as e:
        raise Refused("cannot read %s: %s" % (path, e))


def parse_config(path, text):
    """The file as a dict; an absent or empty file is an empty config. Anything odd is refused."""
    if text is None or not text.strip():
        return {}
    try:
        data = json.loads(text)
    except ValueError as e:
        raise Refused("%s is not valid JSON (%s). Fix it or move it away; nothing was changed." % (path, e))
    if not isinstance(data, dict):
        raise Refused("%s does not hold a JSON object; nothing was changed." % path)
    hooks = data.get("hooks")
    if hooks is not None:
        if not isinstance(hooks, dict):
            raise Refused('"hooks" in %s is not an object; nothing was changed.' % path)
        for event, entries in hooks.items():
            if not isinstance(entries, list):
                raise Refused('"hooks.%s" in %s is not a list; nothing was changed.' % (event, path))
            for entry in entries:
                if not isinstance(entry, dict) or not isinstance(entry.get("hooks", []), list):
                    raise Refused('"hooks.%s" in %s has an entry this installer does not understand; '
                                  "nothing was changed." % (event, path))
    return data


def render(data):
    return json.dumps(data, indent=2, ensure_ascii=False) + "\n"


def commands_of(entry):
    return [str(h.get("command", "")) for h in entry.get("hooks", []) if isinstance(h, dict)]


def is_ours(command, event, legacy):
    """Our hook; on install also the old capture-mode.py when it sits on Stop."""
    if HOOK_FILE in command:
        return True
    return legacy and event == "Stop" and LEGACY_FILE in command


def strip_ours(entries, event, legacy):
    """Remove our handlers from a list of hook entries. Returns (kept entries, index of the first removal or None)."""
    kept, first = [], None
    for entry in entries:
        handlers = entry.get("hooks", [])
        mine = [h for h in handlers if isinstance(h, dict) and is_ours(str(h.get("command", "")), event, legacy)]
        if not mine:
            kept.append(entry)
            continue
        if first is None:
            first = len(kept)
        rest = [h for h in handlers if not any(h is m for m in mine)]
        if rest:                       # the user's own handlers in the same entry stay
            e = dict(entry)
            e["hooks"] = rest
            kept.append(e)
    return kept, first


def hook_command(python, runtime_file, event, agent_id):
    return "%s %s %s --agent %s" % (shlex.quote(python), shlex.quote(runtime_file), event, agent_id)


def build_entry(command, timeout, matcher):
    entry = {}
    if matcher:
        entry["matcher"] = matcher
    entry["hooks"] = [{"type": "command", "command": command, "timeout": timeout}]
    return entry


def install_into(data, agent, python, runtime_file):
    spec = AGENTS[agent]
    hooks = data.setdefault("hooks", {})
    for event, name, timeout, matcher in spec["events"]:
        entries, first = strip_ours(hooks.get(event, []), event, True)
        entry = build_entry(hook_command(python, runtime_file, name, spec["id"]), timeout, matcher)
        entries.insert(len(entries) if first is None else first, entry)
        hooks[event] = entries
    return data


def uninstall_from(data):
    """Take our entries out; prune what that leaves empty. Returns the commands of the removed handlers."""
    hooks = data.get("hooks")
    if not isinstance(hooks, dict):
        return []
    removed = []
    for event in list(hooks):
        entries, first = strip_ours(hooks[event], event, False)
        if first is None:
            continue
        for entry in hooks[event]:
            removed.extend(c for c in commands_of(entry) if is_ours(c, event, False))
        if entries:
            hooks[event] = entries
        else:
            del hooks[event]
    if not hooks:
        data.pop("hooks", None)
    return removed


def other_cli_hooks(data):
    hooks = data.get("hooks") or {}
    return [event for event, entries in hooks.items() for e in entries
            for c in commands_of(e) if "zekra hook " in c]


# ------------------------------------------------------------------------------ the plan


class Change:
    """One file to write (text) or remove (text is None)."""

    def __init__(self, path, old, new, what, backup=True, mode=0o600):
        self.path, self.old, self.new, self.what, self.backup, self.mode = path, old, new, what, backup, mode

    @property
    def noop(self):
        return self.old == self.new


def plan_config(agent, env, python, runtime_file, uninstall, notes):
    """The change for one agent's config file, and (for uninstall) the hook scripts its removed entries named."""
    path = config_path(agent, env)
    text = read_text(path)
    data = parse_config(path, text)
    label = AGENTS[agent]["label"]
    if uninstall:
        if text is None:
            notes.append("%s: %s does not exist, nothing to remove." % (label, path))
            return Change(path, None, None, label), []
        removed = uninstall_from(data)
        if not removed:
            new = text                                     # nothing of ours in it: not a byte changes
            notes.append("%s: no Zekra hooks in %s." % (label, path))
        else:
            new = None if (not data and not os.path.exists(path + BACKUP_SUFFIX)) else render(data)
            notes.append("%s: removed %d Zekra hook(s) from %s." % (label, len(removed), path))
        scripts = []
        for command in removed:
            try:
                parts = shlex.split(command)
            except ValueError:
                continue
            if len(parts) > 1 and os.path.basename(parts[1]) == HOOK_FILE and parts[1] not in scripts:
                scripts.append(parts[1])
        return Change(path, text, new, label, backup=False), scripts
    if data.get("disableAllHooks") is True:
        notes.append("%s: warning: %s sets disableAllHooks, so no hook will run until that is removed." % (label, path))
    for event in sorted(set(other_cli_hooks(data))):
        notes.append("%s: warning: `zekra hook ...` already runs on %s in %s; recall would be injected twice. "
                     "Keep one of them." % (label, event, path))
    new = render(install_into(data, agent, python, runtime_file))
    return Change(path, text, new, label), []


def plan_runtime(source, runtime_file, uninstall, still_used, notes):
    with open(source, "rb") as fh:
        want = fh.read()
    try:
        with open(runtime_file, "rb") as fh:
            have = fh.read()
    except FileNotFoundError:
        have = None
    except OSError as e:
        raise Refused("cannot read %s: %s" % (runtime_file, e))
    if uninstall:
        if have is None:
            return None
        if still_used:
            notes.append("kept %s: another agent still uses it." % runtime_file)
            return None
        if have != want:
            notes.append("left %s in place: it differs from this checkout's zekra_hooks.py." % runtime_file)
            return None
        return Change(runtime_file, have, None, "runtime copy", backup=False, mode=0o644)
    if have is not None and have != want and MARKER not in have[:2000].decode("utf-8", "replace"):
        raise Refused("%s exists and is not a Zekra hook file; move it away or pick --runtime-dir. "
                      "Nothing was changed." % runtime_file)
    return Change(runtime_file, have, want, "runtime copy", backup=False, mode=0o644)


# ------------------------------------------------------------------------------ writing


def write_atomic(path, data, mode):
    target = real(path)
    os.makedirs(os.path.dirname(target), exist_ok=True)
    try:
        mode = os.stat(target).st_mode & 0o777           # an existing file keeps its permissions
    except OSError:
        pass
    fd, tmp = tempfile.mkstemp(prefix=".zekra-", dir=os.path.dirname(target))
    try:
        with os.fdopen(fd, "wb") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, mode)
        os.replace(tmp, target)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def as_bytes(text):
    return text if isinstance(text, bytes) else text.encode("utf-8")


def apply_change(ch):
    target = real(ch.path)
    if ch.new is None:
        if os.path.exists(target):
            os.unlink(target)
        return
    if ch.backup and ch.old is not None and not os.path.exists(ch.path + BACKUP_SUFFIX):
        shutil.copy2(target, real(ch.path + BACKUP_SUFFIX))
    write_atomic(ch.path, as_bytes(ch.new), ch.mode)


def show_diff(ch, out):
    if isinstance(ch.new, bytes) or isinstance(ch.old, bytes):
        out.write("  %s: %s\n" % (ch.path, "remove" if ch.new is None else "write %d bytes" % len(ch.new)))
        return
    old = (ch.old or "").splitlines(True)
    new = (ch.new or "").splitlines(True)
    for line in difflib.unified_diff(old, new, "a/" + ch.path, "b/" + ch.path, n=1):
        out.write("  " + line.rstrip("\n") + "\n")


# ------------------------------------------------------------------------------ main


def build_parser():
    p = argparse.ArgumentParser(prog="install.py", description="Install or remove the Zekra hooks for Claude Code and Codex.")
    p.add_argument("--agent", choices=("claude", "codex", "all"), default="all",
                   help="which agent to set up; 'all' (default) takes the ones found on this machine")
    p.add_argument("--uninstall", action="store_true", help="remove the Zekra hooks again")
    p.add_argument("--dry-run", action="store_true", help="show what would change and write nothing")
    p.add_argument("--runtime-dir", default="", help="where the hook script is copied (default ~/.zekra/hooks)")
    p.add_argument("--python", default="python3", help="interpreter named in the hook commands (default python3)")
    return p


def main(argv=None, env=None, out=None):
    out = out or sys.stdout
    env = os.environ if env is None else env
    try:
        args = build_parser().parse_args(argv)
    except SystemExit as e:
        return 2 if e.code else 0
    if sys.version_info < (3, 8):
        out.write("zekra hooks need Python 3.8 or newer.\n")
        return 2
    if os.name != "posix":
        out.write("The installer supports Linux and macOS only.\n")
        return 2
    source = os.path.join(os.path.dirname(os.path.abspath(__file__)), HOOK_FILE)
    if not os.path.isfile(source):
        out.write("%s is missing next to install.py.\n" % HOOK_FILE)
        return 2
    runtime_dir = os.path.abspath(os.path.expanduser(args.runtime_dir)) if args.runtime_dir \
        else os.path.join(home_of(env), ".zekra", "hooks")
    runtime_file = os.path.join(runtime_dir, HOOK_FILE)

    agents = [a for a in ("claude", "codex") if args.agent in (a, "all") and (args.agent != "all" or detected(a, env))]
    if not agents:
        out.write("Neither Claude Code nor Codex was found. Use --agent claude or --agent codex to set one up anyway.\n")
        return 1

    notes, changes, scripts = [], [], [runtime_file]
    try:
        for agent in agents:
            ch, named = plan_config(agent, env, args.python, runtime_file, args.uninstall, notes)
            changes.append(ch)
            scripts.extend(s for s in named if s not in scripts)
        if args.uninstall:
            others = []                                    # the configs we are not touching still use the script?
            for agent in ("claude", "codex"):
                if agent not in agents:
                    try:
                        others.append(read_text(config_path(agent, env)) or "")
                    except Refused:
                        others.append(HOOK_FILE + " " + " ".join(scripts))   # cannot tell: keep the script
            for script in scripts:
                rt = plan_runtime(source, script, True, any(script in t for t in others), notes)
                if rt is not None:
                    changes.append(rt)
        else:
            changes.append(plan_runtime(source, runtime_file, False, False, notes))
    except Refused as e:
        out.write("zekra hooks: %s\n" % e)
        return 2

    todo = [c for c in changes if not c.noop]
    for n in notes:
        out.write(n + "\n")
    if args.dry_run:
        out.write("Dry run, nothing is written.\n")
        for c in todo:
            show_diff(c, out)
        if not todo:
            out.write("Already up to date.\n")
        return 0
    try:
        for c in todo:
            apply_change(c)
    except OSError as e:
        out.write("zekra hooks: could not write: %s\n" % e)
        return 2
    if args.uninstall:
        for script in scripts:
            try:
                os.rmdir(os.path.dirname(script))      # only when nothing else (the state folder) is in it
            except OSError:
                pass
    for c in changes:
        if c.noop:
            out.write("%s: already up to date (%s).\n" % (c.what, c.path))
        elif c.new is None:
            out.write("%s: removed %s.\n" % (c.what, c.path))
        elif c.what != "runtime copy":
            out.write("%s: wrote %s%s.\n" % (c.what, c.path,
                                             ", original kept as " + c.path + BACKUP_SUFFIX
                                             if c.backup and c.old is not None else ""))
        else:
            out.write("hook script: %s.\n" % c.path)
    if not args.uninstall:
        out.write("\nNext:\n"
                  "  - Reads switch on once a token is configured: ZEKRA_API_URL and ZEKRA_TOKEN in the environment, "
                  "or ~/.zekra/config.json.\n"
                  "  - Writes (retain, experiences) are opt-in: ZEKRA_CAPTURE=1.\n"
                  "  - Check it: python3 %s doctor\n" % shlex.quote(runtime_file))
        if "claude" in agents:
            out.write("  - Claude Code reads hooks when a session starts: open a new session (or review them in /hooks).\n")
        if "codex" in agents:
            out.write("  - Codex asks you to trust new hooks once: open /hooks in Codex and approve the Zekra entries.\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
