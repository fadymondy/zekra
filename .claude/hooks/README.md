# Zekra agent hooks

Automatic recall and retain for **Claude Code** and **Codex**. Full guide:
[docs/capture-hook.md](../../docs/capture-hook.md).

| File | What it is |
|---|---|
| `zekra_hooks.py` | The hooks. One standard-library module (Python 3.8+) behind every event: `session-start`, `prompt`, `tool-failure`, `tool-result`, `stop`, `session-end`, plus `doctor`. |
| `install.py` | Registers (or removes) the hooks in `~/.claude/settings.json` and `~/.codex/hooks.json`. Idempotent, touches only its own entries, `--dry-run` shows the diff. |
| `capture-mode.py` | The original `Stop` hook, kept as a thin wrapper over `zekra_hooks.py stop` so existing settings keep working. |
| `tests/` | Unit and end-to-end tests against a fake Zekra server. |

```bash
python3 .claude/hooks/install.py             # every agent found on this machine
python3 .claude/hooks/install.py --dry-run   # what would change
python3 .claude/hooks/install.py --uninstall

cd .claude/hooks && python3 -W error -m unittest discover -s tests -q
```

Reading (a briefing at session start, recall on every prompt) is on once a token is configured.
**Writing is opt-in**: `ZEKRA_CAPTURE=1` retains durable turns and sends tool failures and user
corrections as experiences; `ZEKRA_HOOK_REFLECT=1` rebuilds the mental models at the end of a session.
A hook never blocks the agent: any failure exits 0 silently, one time budget per call, a circuit
breaker after an outage, and secrets are redacted before anything leaves the machine.

The shape (shared core, thin per-agent entry points, briefing, recall, write-back, an installer that
only touches its own entries) is borrowed from the coding-agent integrations of
[Hindsight](https://github.com/hindsightai/hindsight) (MIT). Ideas only, no code.
