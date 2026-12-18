#!/usr/bin/env python3
"""Zekra capture mode — SPEC §6. The original entry point of the Claude Code `Stop` hook.

Kept so that settings that already point at this file keep working. It is now a thin wrapper:
the whole hook set (session briefing, per-prompt recall, capture, tool-failure and correction
notes, mental-model reflect) lives in `zekra_hooks.py` next to this file, and this entry point
runs its `stop` event. Same contract as before:

  - OPT-IN: does nothing unless ZEKRA_CAPTURE=1;
  - best effort: any error exits 0 silently, never adds more than a couple of seconds;
  - what it keeps is a turn that states a decision / correction / fact, with <private> spans and
    anything that looks like a secret removed.

Config comes from the environment (ZEKRA_API_URL, ZEKRA_TOKEN, ZEKRA_NAMESPACE, ZEKRA_AGENT_ID)
or from ~/.zekra/config.json; see docs/capture-hook.md. To get the other hooks, run
`python3 .claude/hooks/install.py` (it registers `zekra_hooks.py` for every event).
"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

if __name__ == "__main__":
    try:
        import zekra_hooks
    except Exception:  # a broken install must never break the agent
        sys.exit(0)
    sys.exit(zekra_hooks.main(["stop"]))
