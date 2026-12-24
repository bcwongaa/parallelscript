#!/usr/bin/env python3
"""Sequential post-M7 hardening sessions; durable systemd driver.

Owner directive 2026-10-18: primary claude-opus-5-5 (native login), falling back to
gpt-6.2-sol and then grok-4.7 (CLIProxyAPI) when the primary is limited or down; return
to Opus as soon as it is available again. 500 turns per session, xhigh effort.
"""
from __future__ import annotations

import fcntl
import re
import json
import os
from pathlib import Path
import signal
import subprocess
import threading
import time

from driver import REPO, session_env

DEFAULT_CHAIN = [  # (model id, via CLIProxyAPI) in priority order
    ("claude-opus-5-5", True),
    ("gpt-6.2-sol", True),
    ("grok-4.7", True),
]
# Owner 2026-12-24: "use agy and also the claude account in cliproxyapi. continue until 25dec 3pm hkt."
# Account-pinned models are accepted only in these exact forms (account prefix -> upstream model).
PINNED = {
    "claude-bryan/claude-opus-5-6": True,   # Claude Code through CLIProxyAPI, claude-bryan account only
    "agy/claude-opus-5-5-high": False,      # Antigravity CLI (agy) with its own Google login
    "agy/gemini-4-neon-xhigh": False,       # owner 2026-12-24 10:00: "continue on gemini neon"
}


def model_chain(override: str) -> list[tuple[str, bool]]:
    requested = list(dict.fromkeys(m.strip() for m in override.split(",") if m.strip()))
    if not requested:
        return DEFAULT_CHAIN.copy()
    known = dict(DEFAULT_CHAIN)
    for model in requested:
        account, separator, base = model.rpartition("/")
        if model in PINNED:
            continue
        if base not in known or (separator and not (
                base == "grok-4.7" and re.fullmatch(r"grok-[a-z0-9-]+", account))):
            raise ValueError(f"Unknown hardening model: {model}")
    if any(m in PINNED for m in requested):  # an explicit owner chain keeps the owner's order
        return [(m, PINNED.get(m, known.get(m.rsplit("/", 1)[-1], True))) for m in requested]
    return [(model, proxy) for base, proxy in DEFAULT_CHAIN for model in requested
            if model.rsplit("/", 1)[-1] == base]


CHAIN = model_chain(os.environ.get("PTS_HARDENING_MODELS", ""))
MODEL = CHAIN[0][0]
VIA_PROXY = CHAIN[0][1]
MAX_TURNS = 500
SESSION_TIMEOUT = 8 * 3600
# A later chain entry (agy) runs shorter sessions so the driver returns to the first entry once its
# paced allowance reopens; work is committed slice by slice, so a cut session loses nothing pushed.
FALLBACK_SESSION_TIMEOUT = 2 * 3600
# Usage budget (owner, 2026-10-26: "be more reasonable in using the limit weekly and stop when we
# are using too much"). Claude plan utilization comes from Claude Code's rate_limit_event.
WEEK = 7 * 24 * 3600
# Owner 2026-12-08: "target using up to 80% of weekly and 75% of 5h limit" (replaces the 70% pacing).
OPUS_WEEKLY_CAP = 0.80      # the driver never takes the weekly window past this; the rest is the owner's
OPUS_HEADSTART = 0.10       # allowance available at the start of a week
OPUS_FIVE_HOUR_START = 0.75 # don't start (and stop) a Claude session at or above this 5-hour utilization
OPUS_HARD_STOP = OPUS_WEEKLY_CAP  # stop a running session at this weekly utilization
CLAUDE_AUTH_DIR = Path.home() / ".cli-proxy-api"
USAGE_POLL = 300            # seconds between Claude account usage checks during a session
# gpt-6.2-sol / grok-4.7 give no utilization signal, so cap their sessions per day.
FALLBACK_SESSIONS_PER_DAY = int(os.environ.get("PTS_PROXY_SESSIONS_PER_DAY", "3"))
RUN_UNTIL = float(os.environ.get("PTS_HARDENING_UNTIL", "0")) or None
# Owner 2026-12-24 22:49 HKT: "continue with all limit removed before 25 Dec 1500 GMT+8".
# Lifts the driver's own Claude usage caps and daily-share pacing for a bounded run (agy Gemini keeps
# its daily share: owner 2026-12-24 23:15 "For neon you just need to follow the daily usage")
# only; provider limits, paid-overage blocks, refusal pauses and the deadline still apply.
NO_LOCAL_LIMITS = os.environ.get("PTS_NO_LOCAL_LIMITS") == "1"


def local_limits_off(now: float | None = None) -> bool:
    now = time.time() if now is None else now
    return NO_LOCAL_LIMITS and bool(RUN_UNTIL) and now < RUN_UNTIL
TASK_SCOPE = tuple(os.environ.get("PTS_HARDENING_TASKS", "").split())
LIMIT_RE = re.compile(r"usage limit|rate.?limit|limit reached|hit your limit|quota|429|overloaded|"
                      r"insufficient|exhausted|credit balance|too many requests", re.I)
ROOT = Path.home() / ".local/state/pts-hardening"
PLAN = REPO / "docs/agent/HARDENING_PLAN.md"
DONE = REPO / "docs/agent/HARDENING_DONE"
PROMPT = """CURRENT OWNER TASK: continue the post-M7 hardening phase, not the old M0-M7 build.
You are running as {model} at {effort} effort. The driver picks among the owner's approved models
for this run ({chain}) and switches when one is limited. Subagents
use the same model as you ({model}); specify it explicitly for any additional Agent call.
Read docs/agent/HARDENING_PLAN.md FIRST; it overrides the historical phase/stop rule in CLAUDE.md.
Then read PROGRESS.md, decisions and the relevant spec/review evidence. Historical docs/agent/DONE
is NOT a reason to stop. Work on the first unchecked ([ ]) unblocked task; once it is done and pushed,
continue with the next one while your context stays under ~60%. Use the named reproducer and reviewer subagents on every
substantive task. Writing children must have isolated worktrees; no shared dirty tree. Parent
verifies child claims by running tests itself. Follow TDD RED-GREEN-REFACTOR and preserve failing
evidence. You have up to 500 turns: commit and push each green slice as soon as it is green rather
than holding it to the end, so a session that runs out of turns never loses work.
Commit and push green work to origin main according to the local project workflow. Run the full
suite with 4 parallel jobs (-p 4 -parallel 4, GOMAXPROCS=4). NEVER wait or poll for GitHub CI:
check recent runs once at session start (non-blocking), fix any failed run first, backfill run
IDs, and otherwise tick a slice on a green local suite with "CI: pending".
Update plan, progress, docs and consolidated review findings; do not alter tools/agent/.
Every result must be backed by real execution. Never tick blocked/deferred scope as finished.
SPLIT AND TIME-BOX RULES (owner, 2026-10-22; these override "no scope dropped" wording in the plan):
- Never create a task ID longer than the top-level ID plus three suffix characters (H09b5c, H12a1).
  If more structure is needed, use a plain bullet list inside the task, not deeper IDs.
- Never split a remainder again. If a slice can't be finished: when what remains is correctness or
  memory safety, keep working on it; when it is precision, performance, generated-code size or other
  refinement where programs already behave correctly, record it in docs/agent/DEFERRED.md (reproducer,
  skipped test if useful, owning later task such as H25/H27), mark it `- [~]` with a pointer, and move on.
- A top-level task that has used 6 sessions without finishing is time-boxed the same way.
- `[~]` is not `[x]`: deferred scope stays listed in DEFERRED.md and in HARDENING_DONE.
Before ending, checkpoint and end with SESSION_RESULT: done=<ids> next=<id> green=<yes|no>.
If the model's usage limit is hit, checkpoint and exit; the driver switches models.
No asking the owner for routine decisions: act within the supplied plan and locked constraints.
If a task is refused by the model provider, record it as blocked with the exact error and move to
an independent permitted task. Do not retry provider-refused work, rephrase it, or delegate or
switch providers to complete it. Do not develop exploits, reproduce security vulnerabilities,
conduct offensive testing or cryptanalysis, or ask another agent to do so. Ordinary language
correctness, defensive fixes without exploit development, and functional tests are allowed.
SUBAGENTS: the Agent tool's model field accepts only aliases; omit it or use "opus", which the
driver maps to {model}. Never pass "fable" or any other alias (that selects a different model).
First check git status. Review and verify interrupted changes; commit green work or preserve it
with a checkpoint note. Do not silently discard it.
"""


def work_prompt(model: str, scope: tuple[str, ...] = TASK_SCOPE) -> str:
    prompt = PROMPT.format(model=model, effort=effort(model), chain=", ".join(m for m, _ in CHAIN))
    if is_agy(model):
        prompt += AGY_NOTE
    if not scope:
        return prompt
    return (f"This session is limited to {', '.join(scope)} in that order. This scope takes precedence "
            "over the plan order and historical repository instructions. Do not work on other tasks, "
            "including unrelated CI failures. Stop after the scoped tasks or at a checkpoint if blocked.\n\n"
            + prompt)


AGY_NOTE = """ANTIGRAVITY CLI SESSION: you run in agy inside a sandbox, in your own clone of the repository
(same origin; push to origin main as usual). Nobody can answer ask_question, ask_permission or
ask_custom_permission, so never call them. The reproducer and reviewer roles are subagents you create
with define_subagent and run with invoke_subagent, leaving any model field unset so they use your model;
give each writing subagent its own git worktree under /tmp/agy-worktrees and remove it when done.
The Agent-tool and Claude Code alias notes above do not apply here. Do not use browser, image
generation, schedule, send_message, manage_inbox, run_workflow, remote agent, plugin or MCP tools.
Only your clone, /tmp and your caches are writable; the rest of the machine and local network services
are deliberately unavailable. Do not change tools/agent/, .claude/, .github/, CLAUDE.md, AGENTS.md,
.mcp.json or .gitmodules: the owner reviews those, and the driver pauses the run if a push touches them.
"""


def is_agy(model: str) -> bool:
    return model.startswith("agy/")


def effort(model: str) -> str:
    """agy model ids fix their effort with a suffix (-high, -xhigh)."""
    return model.rsplit("-", 1)[-1] if is_agy(model) else "xhigh"


def agy_quota_group(model: str) -> str:
    """agy usage group a model draws on: Claude/GPT share one, Gemini models the other."""
    return "gemini" if "gemini" in model else "claude"


AGENT_PROMPTS = {
    "reproducer": ("Design a regression for an ordinary language or toolchain correctness defect",
                   "Follow the parent's permitted task scope. Use ordinary functional tests, not exploit or vulnerability reproduction. Do not revisit refused work. Report commands, exit codes and exact evidence. Never tick tasks or commit the parent's dirty work. Writing requires an isolated worktree explicitly assigned by parent. Do not inspect secrets."),
    "reviewer": ("Independent read-only review of the current hardening slice",
                 "Review only the supplied permitted slice for compiler correctness, JS semantics, regressions and test quality. Report defensive findings without exploit development or vulnerability reproduction. Do not revisit refused work. Read-only; never edit, commit or tick tasks. Return findings with file and line, distinguishing verified evidence from suspicions. No secret access."),
}


def agents(model: str = MODEL) -> dict:
    return {name: {"description": d, "model": model, "prompt": pr} for name, (d, pr) in AGENT_PROMPTS.items()}


AGENTS = agents()


def via_proxy(model: str) -> bool:
    return False if is_agy(model) else dict(CHAIN)[model]


def env(model: str = MODEL) -> dict:
    e = session_env(via_proxy(model))
    if is_agy(model):  # allow-listed environment only: no proxy or API credentials, no host TMPDIR
        e = {k: v for k, v in e.items() if k in AGY_ENV_KEEP}
        e.update({"HOME": str(Path.home()), "GOMAXPROCS": "4"})
        e.update({k: str(AGY_CACHE / sub) for k, sub in AGY_CACHE_ENV.items()})
        return e
    e.update({
        "CLAUDE_CODE_EFFORT_LEVEL": "xhigh",
        "CLAUDE_CODE_SUBAGENT_MODEL": model,
        "ANTHROPIC_DEFAULT_OPUS_MODEL": model,
        "ANTHROPIC_DEFAULT_SONNET_MODEL": model,
        "ANTHROPIC_DEFAULT_HAIKU_MODEL": model,
        "GOMAXPROCS": "4",
    })
    return e


def cmd(model: str = MODEL) -> list[str]:
    if is_agy(model):
        return jail(["agy", "-p", work_prompt(model), *agy_args(model), "--dangerously-skip-permissions"])
    return ["claude", "-p", work_prompt(model), "--model", model, "--effort", "xhigh",
            "--dangerously-skip-permissions", "--settings", str(REPO / "tools/agent/claude-settings.json"),
            "--agents", json.dumps(agents(model)), "--max-turns", str(MAX_TURNS),
            "--output-format", "stream-json", "--verbose"]


BUS = ROOT / "agy-bus"  # filtered D-Bus socket: agy reaches only its own login and gh's token in the keyring
_bus_proc: subprocess.Popen | None = None
PASTA = Path.home() / ".local/opt/passt/usr/bin/pasta"
# agy never sees the owner's checkout or $HOME: it works in its own clone (pushing to the same origin)
# inside an otherwise empty home, with its own copy of agy's state. AGY_HOME itself is never mounted:
# each bind source is a direct child of it, so the jail can write inside them but cannot replace them
# (e.g. with a symlink to $HOME) — and every source is lstat-checked before each mount.
AGY_HOME = Path.home() / ".local/share/pts-agy"
AGY_REPO = AGY_HOME / "repo"
AGY_TMP = AGY_HOME / "tmp"
AGY_CACHE = AGY_HOME / "cache"
AGY_STATE = AGY_HOME / "state"   # private agy state; host agy (owner, Hermes skill, cron) never reads it
AGY_STATE_MOUNTS = {"gemini": ".gemini", "antigravity-config": ".config/antigravity",
                    "antigravity-cache": ".cache/antigravity"}
AGY_CACHE_ENV = {"GOCACHE": "go-build", "GOMODCACHE": "gomod", "GOPATH": "gopath", "PTS_CACHE_DIR": "pts",
                 "npm_config_cache": "npm", "XDG_CACHE_HOME": "xdg"}
AGY_ENV_KEEP = ("PATH", "LANG", "LC_ALL", "TERM", "USER", "LOGNAME", "SHELL")
RESOLV = ROOT / "agy-resolv.conf"
SECRET_ITEMS = ("antigravity-unified", "gh:github.com")  # keyring items agy may read: its own login, gh
# Owner-only harness paths: an agy push touching these pauses the run (they steer unsandboxed sessions).
PROTECTED = ("tools/agent/", ".claude/", ".mcp.json", "CLAUDE.md", "AGENTS.md", "CLAUDE.local.md", ".gitmodules",
             ".githooks/", ".github/")
PRIVATE_NETS = ("10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, 169.254.0.0/16, "
                "127.0.0.0/8, 224.0.0.0/4")
GIT_SAFE = ["git", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"]


def agy_args(model: str) -> list[str]:
    # useG1Credits false: plan quota only, never paid AI-credit overage.
    return ["--model", model.split("/", 1)[1], "--no-server", "--settings", json.dumps({"useG1Credits": False}),
            "--output-format", "stream-json"]


def sandbox() -> list[str]:
    """bubblewrap jail for agy, which has no deny rules like claude-settings.json. System dirs read-only;
    $HOME is an empty tmpfs with only agy's clone, agy's own state, its build caches and the toolchains
    (read-only) mounted back. /run (docker, system bus) is hidden; the session bus is the filtered proxy."""
    home, run = Path.home(), f"/run/user/{os.getuid()}"
    args = ["bwrap", "--die-with-parent", "--unshare-pid", "--unshare-ipc", "--unshare-user",
            "--uid", str(os.getuid()), "--gid", str(os.getgid()), "--cap-drop", "ALL",
            "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/run",
            "--dir", "/run/systemd/resolve", "--ro-bind", str(RESOLV), "/run/systemd/resolve/stub-resolv.conf",
            "--dir", run, "--bind", str(BUS), f"{run}/bus",
            "--setenv", "DBUS_SESSION_BUS_ADDRESS", f"unix:path={run}/bus", "--setenv", "TMPDIR", "/tmp",
            "--setenv", "HOME", str(home), "--tmpfs", str(home), "--bind", checked_dir(AGY_TMP), "/tmp"]
    for ro in (home / ".local/go", home / ".local/node", home / ".local/bin/agy", home / ".local/bin/gh",
               home / ".gitconfig", home / ".config/gh"):
        if ro.exists():
            args += ["--ro-bind", str(ro), str(ro)]
    mounts = [(AGY_REPO, AGY_REPO), (AGY_CACHE, AGY_CACHE)]
    mounts += [(AGY_STATE / src, home / dst) for src, dst in AGY_STATE_MOUNTS.items()]
    for src, dst in mounts:
        args += ["--bind", checked_dir(src), str(dst)]
    return args


def checked_dir(path: Path) -> str:
    """A bind source must be a real directory we own, never a symlink: bwrap would follow a link the jail
    planted and mount the target (e.g. the real $HOME) writable. Parents up to AGY_HOME are checked too."""
    import stat
    for p in [path, *path.parents]:
        st = os.lstat(p)
        if stat.S_ISLNK(st.st_mode) or not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid():
            raise RuntimeError(f"unsafe agy bind source {p}")
        if p == AGY_HOME:
            break
    return str(path)


def jail(argv: list[str]) -> list[str]:
    """Own network namespace (pasta): internet only; LAN, WireGuard, docker and the host's loopback
    services (CLIProxyAPI, Hermes) are unreachable. The firewall is set before dropping privileges."""
    nft = "/usr/sbin/nft"
    fw = (f"{nft} add table inet jail && {nft} add chain inet jail out '{{ type filter hook output priority 0; "
          f"policy accept; }}' && {nft} add rule inet jail out oifname lo accept && {nft} add rule inet jail out "
          f"ip daddr '{{ {PRIVATE_NETS} }}' reject && {nft} add rule inet jail out meta nfproto ipv6 reject")
    return [str(PASTA), "--config-net", "--quiet", "-t", "none", "-u", "none", "-T", "none", "-U", "none",
            "--no-map-gw", "--", "sh", "-c", fw + ' && exec "$@"', "jail", *sandbox(), "--chdir", str(AGY_REPO),
            *argv]



def ensure_bus() -> None:
    """Start the filtered bus proxy (and the sandbox's resolver/tmp) if not running."""
    global _bus_proc
    for d in (AGY_HOME, AGY_TMP, AGY_CACHE, AGY_STATE, *(AGY_STATE / s for s in AGY_STATE_MOUNTS)):
        d.mkdir(mode=0o700, exist_ok=True)  # direct children of jail-invisible dirs: never jail-replaced
        checked_dir(d)
    RESOLV.write_text("nameserver 1.1.1.1\nnameserver 8.8.8.8\n")
    if _bus_proc and _bus_proc.poll() is None and BUS.exists():
        return
    stop_bus()
    BUS.unlink(missing_ok=True)
    src = os.environ.get("DBUS_SESSION_BUS_ADDRESS") or f"unix:path=/run/user/{os.getuid()}/bus"
    items = [i for i in secret_item_paths() if i]
    if not items:
        raise RuntimeError("agy keyring items not found")
    s, f = "org.freedesktop.secrets", "org.freedesktop.Secret"
    rules = [f"{s}=org.freedesktop.DBus.Properties.Get@/org/freedesktop/secrets",
             f"{s}={f}.Service.OpenSession@/org/freedesktop/secrets",
             f"{s}={f}.Service.Unlock@/org/freedesktop/secrets",
             f"{s}={f}.Collection.SearchItems@/org/freedesktop/secrets/collection/login",
             f"{s}={f}.Session.Close@/org/freedesktop/secrets/session/*"]
    rules += [f"{s}={f}.Item.GetSecret@{p}" for p in items]
    rules += [f"{s}=org.freedesktop.DBus.Properties.Get@{p}" for p in items]
    _bus_proc = subprocess.Popen(["xdg-dbus-proxy", src, str(BUS), "--filter", *[f"--call={r}" for r in rules]])
    for _ in range(50):
        if BUS.exists():
            return
        time.sleep(0.1)
    stop_bus()
    raise RuntimeError("xdg-dbus-proxy did not create the agy bus socket")


def secret_item_paths() -> list[str]:
    """Object paths of the keyring items agy may read (its login and gh's token), by label."""
    def call(path: str, iface: str, prop: str) -> str:
        return subprocess.run(["gdbus", "call", "--session", "--dest", "org.freedesktop.secrets", "--object-path",
                               path, "--method", "org.freedesktop.DBus.Properties.Get", iface, prop],
                              capture_output=True, text=True, timeout=20).stdout
    login = "/org/freedesktop/secrets/collection/login"
    out = []
    for p in re.findall(re.escape(login) + r"/\d+", call(login, "org.freedesktop.Secret.Collection", "Items")):
        label = call(p, "org.freedesktop.Secret.Item", "Label")
        if any(f"on '{name}'" in label for name in SECRET_ITEMS):
            out.append(p)
    return out


def stop_bus() -> None:
    global _bus_proc
    if _bus_proc and _bus_proc.poll() is None:
        _bus_proc.terminate()
        try:
            _bus_proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            _bus_proc.kill()
            _bus_proc.wait()
    _bus_proc = None


def credits_enabled() -> bool:
    """Fail closed if agy's private state turns paid AI-credit overage on. The files are jail-writable,
    so read them without following links, regular files only, size-capped, and parse them as JSON (so
    escaped keys count); anything other than a literal false, or an unreadable settings file, counts as on."""
    import stat

    def on(x: object) -> bool:
        if isinstance(x, dict):
            return any((k == "useG1Credits" and v is not False) or on(v) for k, v in x.items())
        return isinstance(x, list) and any(on(v) for v in x)

    for dirpath, dirnames, filenames in os.walk(AGY_STATE, followlinks=False):
        dirnames[:] = [d for d in dirnames if d not in ("brain", "conversations", "log", "media_cas", "builtin")]
        for name in filenames:
            if not name.endswith(".json"):
                continue
            try:
                fd = os.open(os.path.join(dirpath, name), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            except OSError:
                return True
            try:
                if not stat.S_ISREG(os.fstat(fd).st_mode):
                    return True
                raw = os.read(fd, 1 << 20)
            finally:
                os.close(fd)
            try:
                if on(json.loads(raw.decode("utf-8", "replace"))):
                    return True
            except ValueError:
                if name.startswith("settings") or b"G1" in raw:
                    return True
    return False


def fetch_origin(timeout: float = 180) -> bool:
    try:
        return subprocess.run([*GIT_SAFE, "fetch", "-q", "origin", "main"], cwd=REPO, capture_output=True,
                              timeout=max(10, timeout)).returncode == 0
    except subprocess.TimeoutExpired:
        return False


def protected_changes(before: str) -> list[str] | None:
    """Owner-only harness paths changed between `before` and origin/main (what agy pushed), both sides of
    renames included. Runs against the host checkout's object store with hooks and fsmonitor disabled.
    None when origin could not be fetched (callers fail closed)."""
    if not fetch_origin():
        return None
    p = subprocess.run([*GIT_SAFE, "diff", "--name-only", "--no-renames", "-z", before, "origin/main"],
                       cwd=REPO, capture_output=True, text=True)
    if p.returncode:
        return None
    names = [n for n in p.stdout.split("\0") if n]
    return sorted({n for n in names if n.startswith(PROTECTED) or n in PROTECTED or
                   n.rsplit("/", 1)[-1] in ("CLAUDE.md", "CLAUDE.local.md", "AGENTS.md")})


def origin_head() -> str:
    """origin/main after a successful fetch, else '' (callers treat that as 'cannot verify')."""
    if not fetch_origin():
        return ""
    return subprocess.run([*GIT_SAFE, "rev-parse", "origin/main"], cwd=REPO, capture_output=True,
                          text=True).stdout.strip()


def sync_agy_clone() -> bool:
    """Fast-forward agy's clone to origin/main before a session (it keeps its own dirty work otherwise)."""
    try:
        return subprocess.run(jail(["sh", "-c", "git fetch -q origin && git merge -q --ff-only origin/main && "
                                                "git submodule update -q --init -- pts/third_party"]),
                              cwd=AGY_HOME, env=env("agy/sync"), capture_output=True,
                              timeout=max(1, min(600, seconds_left(RUN_UNTIL)))).returncode == 0
    except subprocess.TimeoutExpired:
        return False


def agy_mismatch(event: dict, model: str) -> str | None:
    if event.get("event") != "init":
        return None
    init = event.get("init")
    got = init.get("model") if isinstance(init, dict) else None
    return None if got == model.split("/", 1)[1] else str(got or "<missing>")[:80]


def agy_event(event: dict, model: str, saw_init: bool) -> str:
    """Classify one agy stream event: 'init' (model confirmed), 'result', '' (ignore) or a failure
    reason. Any event before a matching init is a failure: the model must be confirmed first."""
    kind = event.get("event")
    if kind == "init":
        m = agy_mismatch(event, model)
        return f"unapproved model {m}" if m else "init"
    if not saw_init:
        return f"{str(kind)[:40]} event before model confirmation"
    return "result" if kind == "result" else ""


def agy_result(event: dict) -> dict | None:
    """agy's final event in the shape the driver uses for Claude Code results."""
    if event.get("event") != "result":
        return None
    r = event.get("result")
    r = r if isinstance(r, dict) else {"status": "ERROR", "error": f"malformed result: {str(r)[:200]}"}
    ok = r.get("status") == "SUCCESS"
    text = r.get("response") if ok else (r.get("error") or r.get("response") or r.get("status") or "")
    return {"type": "result", "subtype": "success" if ok else "error", "is_error": not ok,
            "result": str(text or "")[:4000], "agy": {k: r.get(k) for k in ("status", "conversation_id",
                                                                          "num_turns", "finished_reason")}}


def agy_usage() -> dict | None:
    """agy's provider quota, read inside the jail (agy state under ~/.gemini is agent-writable)."""
    try:
        ensure_bus()
        p = subprocess.run(jail(["agy", "usage", "--json"]), cwd=AGY_HOME, env=env("agy/usage"), capture_output=True,
                           text=True, timeout=max(1, min(60, seconds_left(RUN_UNTIL))))
        d = json.loads(p.stdout)
        return d if isinstance(d, dict) else None
    except (OSError, ValueError, RuntimeError, subprocess.TimeoutExpired):
        return None


def agy_credits() -> int | None:
    """AI-credit balance from `agy -p /credits` (no inference), or None if unreadable."""
    try:
        ensure_bus()
        p = subprocess.run(jail(["agy", "-p", "/credits"]), cwd=AGY_HOME, env=env("agy/credits"),
                           capture_output=True, text=True, timeout=max(1, min(60, seconds_left(RUN_UNTIL))))
        m = re.search(r"Remaining credits\s+(\d+)", p.stdout)
        return int(m.group(1)) if m else None
    except (OSError, RuntimeError, subprocess.TimeoutExpired):
        return None


def agy_paced(model: str, usage: dict | None, now: float | None = None) -> tuple[bool, str, float]:
    """Owner's standing rule (2026-12-08): no model may pass its daily share of a weekly limit (day d of
    the window allows d/7, cumulative). The owner exempted only agy's Claude models (2026-12-21), so this
    applies to Gemini models. Returns (ok, reason, retry_at); no readable weekly bucket counts as ok."""
    from datetime import datetime
    now = time.time() if now is None else now
    if agy_quota_group(model) == "claude":
        return True, "owner exempted agy Claude models from local pacing", now
    # Owner 2026-12-24 23:15 HKT: "For neon you just need to follow the daily usage" -- the
    # PTS_NO_LOCAL_LIMITS switch lifts Claude's caps only; Gemini keeps its daily share.
    d = lambda x: x if isinstance(x, dict) else {}
    groups = d(d(d(usage).get("command")).get("data")).get("groups")
    for g in groups if isinstance(groups, list) else []:
        if agy_quota_group(model) not in str(d(g).get("name", "")).lower():
            continue
        for b in d(g).get("buckets") if isinstance(d(g).get("buckets"), list) else []:
            if d(b).get("window") != "weekly":
                continue
            try:
                used = 1 - float(d(b).get("remaining_fraction"))
                reset = datetime.fromisoformat(str(d(b).get("reset_time")).replace("Z", "+00:00")).timestamp()
            except (TypeError, ValueError, OverflowError, OSError):
                continue
            start = reset - WEEK
            day = min(7, max(1, int((now - start) // DAY) + 1))
            if used < day / 7:
                return True, f"weekly {used:.0%} < daily share {day / 7:.0%}", now
            need = min(7, int(used * 7) + 1)
            retry = reset + 60 if used >= 1 or need > 7 else start + (need - 1) * DAY + 60
            return False, f"weekly {used:.0%} >= daily share {day / 7:.0%}", clamp_reset(retry, now) or now + 3600
    return True, "no weekly bucket", now


def agy_exhausted_reset(usage: dict | None, now: float | None = None, group: str = "claude") -> float | None:
    """Reset time (+60 s, at least 15 min ahead) when the model's agy quota group has an exhausted window.
    Owner 2026-12-21/24: no local weekly/5-hour pacing for this model; only the provider's own limits.
    Malformed data counts as no information."""
    from datetime import datetime
    now = time.time() if now is None else now
    d = lambda x: x if isinstance(x, dict) else {}
    groups = d(d(d(usage).get("command")).get("data")).get("groups")
    resets = []
    for g in groups if isinstance(groups, list) else []:
        if group not in str(d(g).get("name", "")).lower():
            continue
        buckets = d(g).get("buckets")
        for b in buckets if isinstance(buckets, list) else []:
            try:
                left = float(d(b).get("remaining_fraction"))
            except (TypeError, ValueError, OverflowError):
                continue
            if left > 0.001:
                continue
            try:
                resets.append(datetime.fromisoformat(str(d(b).get("reset_time")).replace("Z", "+00:00")).timestamp())
            except (ValueError, OverflowError, OSError):
                resets.append(now + 3600)
    return clamp_reset(max(resets) + 60, now) if resets else None


def session_timeout(model: str) -> float:
    """Shorter agy sessions when a Claude account leads the chain, so the driver returns to it."""
    return FALLBACK_SESSION_TIMEOUT if is_agy(model) and is_claude(CHAIN[0][0]) else SESSION_TIMEOUT


def parse_event(line: str) -> dict | None:
    try:
        d = json.loads(line)
        return d if isinstance(d, dict) else None
    except (ValueError, TypeError):
        return None


def unapproved_model(event: dict, expected: str = MODEL) -> str | None:
    message = event.get("message")
    if not isinstance(message, dict):
        return None
    model = message.get("model")
    # Claude Code labels locally generated API/error notices this way.
    # It is not an inference provider or an alternative selected model.
    if not isinstance(model, str) or model in (expected, "<synthetic>"):
        return None
    # The proxy may return the upstream ID without its account prefix or with a build suffix.
    upstream = expected.rsplit("/", 1)[-1]
    if model == upstream or model.startswith((upstream + "-", expected + "-")):
        return None
    return model


def limit_reset(event: dict) -> float | None:
    """Reset time if this event says the plan limit rejected us, else None."""
    if event.get("type") != "rate_limit_event":
        return None
    info = event.get("rate_limit_info") or {}
    if info.get("status") != "rejected":
        return None
    return float(info.get("resetsAt") or time.time() + 3600)


def windows(event: dict) -> dict | None:
    """{'five_hour': (util, resetsAt), 'seven_day': (util, resetsAt)} from a rate_limit_event."""
    if event.get("type") != "rate_limit_event":
        return None
    w = (event.get("rate_limit_info") or {}).get("unifiedWindows") or {}
    out = {k: (float(v.get("utilization") or 0), float(v.get("resetsAt") or 0))
           for k, v in w.items() if isinstance(v, dict)}
    return out or None


DAY = 24 * 3600


ROUTER_CONF = Path.home() / ".hermes/quota-router.json"


def daily_share_exempt(model: str = MODEL, now: float | None = None) -> bool:
    """True while the owner's temporary exemption for this Claude account is running: the account's
    `daily_share_exempt_until` (ISO time with offset) in quota-router.json, keyed by the account name
    in the model prefix (claude-bryan/...). Same rule as usage_limit_check.py and quota_router.py.
    Unprefixed models, missing or timezone-less values mean no exemption."""
    from datetime import datetime
    now = time.time() if now is None else now
    account = model.split("/", 1)[0] if "/" in model else ""
    try:
        accounts = json.loads(ROUTER_CONF.read_text())["accounts"].values()
        until = next(datetime.fromisoformat(a["daily_share_exempt_until"]) for a in accounts
                     if a.get("name") == account and a.get("daily_share_exempt_until"))
    except (OSError, ValueError, KeyError, TypeError, AttributeError, StopIteration):
        return False
    return until.tzinfo is not None and now < until.timestamp()


def weekly_allowance(reset_at: float, now: float | None = None, model: str = MODEL) -> float:
    """Owner 2026-12-16: "do not one shot the usage". Daily-share pacing: on day d (1..7) of
    the weekly window the run may have used d/7 of the cap, cumulative, so unused days roll forward.
    While the account's daily-share exemption runs, the whole weekly cap is available."""
    now = time.time() if now is None else now
    if daily_share_exempt(model, now):
        return OPUS_WEEKLY_CAP
    elapsed = max(0.0, min(WEEK, now - (reset_at - WEEK)))
    day = min(7, int(elapsed // DAY) + 1)
    return OPUS_WEEKLY_CAP * day / 7


def is_claude(model: str) -> bool:
    return model.startswith("claude")


def claude_usage() -> dict | None:
    """Usage of the enabled CLIProxyAPI Claude accounts, as {'five_hour': (u, reset), 'seven_day': (u, reset)}.

    Takes the highest utilization across enabled accounts (conservative: the proxy round-robins).
    None when no enabled account answers.
    """
    import urllib.request
    from datetime import datetime
    best: dict = {}
    for f in sorted(CLAUDE_AUTH_DIR.glob("claude-*.json")):
        try:
            a = json.loads(f.read_text())
            if a.get("disabled") or a.get("type") != "claude":
                continue
            req = urllib.request.Request("https://api.anthropic.com/api/oauth/usage", headers={
                "Authorization": f"Bearer {a['access_token']}", "anthropic-beta": "oauth-2025-04-20",
                "User-Agent": "claude-cli"})
            j = json.load(urllib.request.urlopen(req, timeout=20))
        except Exception as exc:
            log(f"claude usage check failed for {f.name.split('@')[-1]}: {type(exc).__name__}")
            continue
        for lim in j.get("limits") or []:
            key = {"session": "five_hour", "weekly_all": "seven_day"}.get(lim.get("kind"))
            if not key or lim.get("percent") is None or (lim.get("scope") or {}).get("model"):
                continue
            u = float(lim["percent"]) / 100
            try:
                r = datetime.fromisoformat(str(lim.get("resets_at")).replace("Z", "+00:00")).timestamp()
            except ValueError:
                r = time.time() + 3600
            if u >= best.get(key, (-1, 0))[0]:
                best[key] = (u, r)
    return best or None


def over_caps(win: dict | None, model: str = MODEL) -> str | None:
    """Reason to stop a running Claude session, or None."""
    if not win or local_limits_off():
        return None
    wk, wk_reset = win.get("seven_day", (0, 0))
    allowed = min(OPUS_HARD_STOP, weekly_allowance(wk_reset, model=model)) if wk_reset else OPUS_HARD_STOP
    if wk >= allowed:
        return f"weekly {wk:.0%} >= today's share {allowed:.0%}"
    if win.get("five_hour", (0, 0))[0] >= OPUS_FIVE_HOUR_START:
        return f"5-hour {win['five_hour'][0]:.0%} >= {OPUS_FIVE_HOUR_START:.0%}"
    return None


def budget_ok(win: dict | None, now: float | None = None, model: str = MODEL) -> tuple[bool, str, float]:
    """May an Opus session start? Returns (ok, reason, retry_at)."""
    now = time.time() if now is None else now
    if local_limits_off(now):
        return True, "owner removed local limits until the run deadline", now
    if not win or "seven_day" not in win:
        return True, "no utilization data", now
    wk, wk_reset = win["seven_day"]
    allowed = weekly_allowance(wk_reset, now, model)
    if wk >= allowed:
        # when will the allowance catch up with current use?
        if wk >= OPUS_WEEKLY_CAP:
            retry = wk_reset + 60
        else:
            need_day = min(7, int(wk / OPUS_WEEKLY_CAP * 7) + 1)  # first day whose share covers wk
            retry = wk_reset - WEEK + (need_day - 1) * DAY + 60
        return False, f"weekly {wk:.0%} >= paced allowance {allowed:.0%}", max(retry, now + 900)
    fh = win.get("five_hour")
    if fh and fh[0] >= OPUS_FIVE_HOUR_START:
        return False, f"5-hour window {fh[0]:.0%} >= {OPUS_FIVE_HOUR_START:.0%}", max(fh[1] + 60, now + 900)
    return True, f"weekly {wk:.0%} < allowance {allowed:.0%}", now


def is_content_refusal(event: dict) -> bool:
    if "agy" in event and event.get("is_error"):  # normalised agy result (agy_result)
        text = str(event.get("result", "")).lower()
        return any(s in text for s in ("flagged for possible", "content policy", "safety policy", "policy violation"))
    message = event.get("message")
    if not isinstance(message, dict) or message.get("model") != "<synthetic>":
        return False
    content = message.get("content", [])
    text = " ".join(str(x.get("text", "")) for x in content if isinstance(x, dict)).lower()
    return "flagged for possible cybersecurity risk" in text or "content policy" in text


def has_open_tasks(plan: str) -> bool:
    import re
    return bool(re.search(r"^\s*- \[ \]", plan, re.M))


def seconds_left(deadline: float | None, now: float | None = None) -> float:
    if deadline is None:
        return float("inf")
    return max(0, deadline - (time.time() if now is None else now))


def scoped_tasks_open(plan: str, scope: tuple[str, ...]) -> bool:
    open_tasks = re.findall(r"(?m)^\s*- \[ \] \*\*(H\d+[a-z0-9]*)\b", plan)
    return any(task == root or (task.startswith(root) and task[len(root)].isalpha())
               for task in open_tasks for root in scope)


def pause_for(seconds: float) -> None:
    time.sleep(min(seconds, seconds_left(RUN_UNTIL)))


def complete() -> bool:
    plan, done = PLAN.read_text(), DONE.is_file()
    if any(is_agy(m) for m, _ in CHAIN):  # agy pushes from its own clone: read progress from origin/main
        show = lambda f: subprocess.run([*GIT_SAFE, "show", f"origin/main:{f}"], cwd=REPO, capture_output=True,
                                        text=True)
        p = show(str(PLAN.relative_to(REPO)))
        if p.returncode == 0:
            plan = p.stdout
            done = show(str(DONE.relative_to(REPO))).returncode == 0
    if TASK_SCOPE:
        return not scoped_tasks_open(plan, TASK_SCOPE)
    return done and not has_open_tasks(plan)


def log(text: str) -> None:
    ROOT.mkdir(parents=True, exist_ok=True)
    line = time.strftime("%Y-%m-%d %H:%M:%S ") + text
    print(line, flush=True)
    with (ROOT / "driver.log").open("a") as f:
        f.write(line + "\n")


def notify(text: str) -> None:
    log(text)
    try:
        p = subprocess.run([str(Path.home() / ".local/bin/hermes"), "send", "-q", "-t",
                            "telegram:-1004441160190:228", "[pts-hardening] " + text],
                           capture_output=True, timeout=60)
        if p.returncode:
            log("notification failed; driver continues")
    except Exception as exc:
        log(f"notification failed: {type(exc).__name__}")


def git_head() -> str:
    return subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=REPO, text=True).strip()


def stop_group(p: subprocess.Popen) -> None:
    try:
        os.killpg(p.pid, signal.SIGTERM)
        p.wait(timeout=45)
    except subprocess.TimeoutExpired:
        os.killpg(p.pid, signal.SIGKILL)
        p.wait()
    except ProcessLookupError:
        pass


def stopped(n: int, model: str, reason: str) -> dict:
    """A run_once report for a session the driver refused to start or must pause after."""
    return {"session": n, "rc": None, "model": model, "model_mismatch": False, "limited": False, "reset_at": None,
            "over_budget": False, "progressed": False, "result": None, "log": "", "pause": reason}


VERIFIED = ROOT / "agy-verified-origin"   # last origin/main commit whose harness paths were checked


def verify_origin(n: int, model: str) -> tuple[str, dict | None]:
    """Before any session in a chain that includes agy: origin/main must be fetchable, and every change to
    it since the last verified commit must leave the owner-only harness paths alone. Returns
    (origin_head, None) when fine, else ('', report-to-return). Runs before Claude sessions too, because
    they pull agy's pushes into the owner checkout and execute them unsandboxed."""
    head = origin_head()
    if not head:
        log("agy: cannot fetch origin; cooling down 15 min")
        return "", {**stopped(n, model, ""), "limited": True, "reset_at": time.time() + 900}
    verified = VERIFIED.read_text().strip() if VERIFIED.exists() else head
    if verified != head:
        touched = protected_changes(verified)
        if touched is None:
            return "", {**stopped(n, model, ""), "limited": True, "reset_at": time.time() + 900}
        if touched:  # fail closed: whoever pushed it, the owner reviews harness changes
            (ROOT / "PAUSE").touch()
            return "", stopped(n, model, f"origin/main changed owner-only harness paths {touched} since "
                                         f"{verified[:10]}; review, then write the new commit to {VERIFIED}")
    VERIFIED.write_text(head + "\n")
    return head, None


def run_once(n: int, model: str = MODEL, timeout: float = SESSION_TIMEOUT) -> dict:
    ROOT.mkdir(parents=True, exist_ok=True)
    path = ROOT / f"session-{n:04d}-{time.strftime('%Y%m%d-%H%M%S')}.jsonl"
    deadline = time.time() + timeout
    result = None
    last = ""
    mismatch = False
    saw_init = False
    credits_before = None
    reset_at = None
    over_budget = False
    if any(is_agy(m) for m, _ in CHAIN):
        head, stop = verify_origin(n, model)
        if stop:
            return stop
    if is_agy(model):
        before = head
        if credits_enabled():
            (ROOT / "PAUSE").touch()
            return stopped(n, model, "agy settings enable useG1Credits (paid AI-credit overage)")
        credits_before = agy_credits()
        try:
            ensure_bus()
            if not sync_agy_clone():
                log("agy: clone could not fast-forward to origin/main; continuing on its current branch")
        except (OSError, RuntimeError, subprocess.TimeoutExpired) as exc:
            log(f"agy sandbox setup failed: {type(exc).__name__}: {exc}")
            return {**stopped(n, model, ""), "limited": True, "reset_at": time.time() + 900}
    else:
        before = git_head()
    if not seconds_left(RUN_UNTIL):  # setup ran past the authorised window: start no inference
        return stopped(n, model, "")
    timeout = max(1, min(deadline, time.time() + seconds_left(RUN_UNTIL)) - time.time())
    p = subprocess.Popen(cmd(model), cwd=AGY_HOME if is_agy(model) else REPO, env=env(model),
                         stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True)
    assert p.stdout is not None
    timer = threading.Timer(timeout, lambda: stop_group(p))
    timer.daemon = True
    timer.start()
    stop_watch = threading.Event()
    budget_hit: list = []

    def watch_budget() -> None:
        while not stop_watch.wait(USAGE_POLL):
            w = claude_usage()
            if w:
                LAST_WINDOWS[model] = w
                (ROOT / "usage.json").write_text(json.dumps({"model": model, "at": time.time(), **w}))
            why = over_caps(w, model)
            if why:
                budget_hit.append(w)
                log(f"STOP: Claude {why}; ending the session (work is committed slice by slice)")
                stop_group(p)
                return

    if is_claude(model):
        threading.Thread(target=watch_budget, daemon=True).start()
    elif is_agy(model) and agy_quota_group(model) != "claude":
        def watch_share() -> None:  # stop a Gemini session once its weekly daily share is spent
            while not stop_watch.wait(USAGE_POLL):
                fine, why, _ = agy_paced(model, agy_usage())
                if not fine:
                    budget_hit.append({})
                    log(f"STOP: agy {why}; ending the session (work is committed slice by slice)")
                    stop_group(p)
                    return
        threading.Thread(target=watch_share, daemon=True).start()
    log(f"session {n} started {model} {effort(model)} max_turns={MAX_TURNS}; log={path.name}")
    try:
        with path.open("wb") as f:
            for raw in iter(p.stdout.readline, b""):
                f.write(raw)
                f.flush()
                d = parse_event(raw.decode("utf-8", "replace"))
                if not d:
                    continue
                if is_agy(model):
                    verdict = agy_event(d, model, saw_init)
                    if verdict == "init":
                        saw_init = True
                    elif verdict == "result":
                        result = agy_result(d)
                        if is_content_refusal(result):
                            with (ROOT / "content-refusals.jsonl").open("a") as rf:
                                rf.write(json.dumps({"session": n, "event": result}) + "\n")
                            (ROOT / "PAUSE").touch()
                            log("Upstream content refusal recorded. Pausing to preserve the checkpoint; "
                                "do not retry the refused scope.")
                    elif verdict:
                        mismatch = True
                        log(f"STOP: agy model check failed: {verdict!r}")
                        stop_group(p)
                        break
                    continue  # Claude-format handlers never see agy output
                if d.get("type") == "result":
                    result = d
                if d.get("type") == "assistant" and isinstance(d.get("message"), dict):
                    for x in d["message"].get("content") or []:
                        if isinstance(x, dict) and x.get("type") == "text":
                            last = str(x.get("text", ""))[-500:]
                r_at = limit_reset(d)
                if r_at:
                    reset_at = r_at
                w = windows(d)
                if w:
                    (ROOT / "usage.json").write_text(json.dumps({"model": model, "at": time.time(), **w}))
                    if is_claude(model) and w.get("seven_day", (0, 0))[0] >= OPUS_HARD_STOP:
                        over_budget = True
                        log(f"STOP: weekly utilization {w['seven_day'][0]:.0%} past the driver's hard cap "
                            f"{OPUS_HARD_STOP:.0%}; ending the session (work is committed slice by slice)")
                        stop_group(p)
                        break
                m = unapproved_model(d, model)
                if m:
                    mismatch = True
                    log(f"STOP: unapproved model reported: {m!r}")
                    stop_group(p)
                    break
                if is_content_refusal(d):
                    refusal = {"session": n, "event": d}
                    with (ROOT / "content-refusals.jsonl").open("a") as rf:
                        rf.write(json.dumps(refusal) + "\n")
                    (ROOT / "PAUSE").touch()
                    log("Upstream content refusal recorded. Pausing to preserve the checkpoint; do not retry the refused scope.")
                    stop_group(p)
                    break
        p.wait()
    finally:
        timer.cancel()
        stop_watch.set()
        if p.poll() is None:
            stop_group(p)
    over_budget = over_budget or bool(budget_hit)
    pause = ""
    after = before
    if is_agy(model):
        after = origin_head()
        touched = protected_changes(before) if after else None
        if touched is None:  # can't verify the push now; the next session re-checks from VERIFIED
            log("agy: post-session origin check failed; it will be re-run from the last verified commit")
            after = before
        elif touched:
            (ROOT / "PAUSE").touch()
            pause = f"agy pushed changes to owner-only harness paths {touched}; review before resuming"
        else:
            VERIFIED.write_text(after + "\n")
        credits_after = agy_credits()
        if credits_before is not None and credits_after is not None and credits_after < credits_before:
            (ROOT / "PAUSE").touch()
            pause = pause or f"agy AI-credit balance fell {credits_before} -> {credits_after}; paid overage was used"
    text = str((result or {}).get("result", "")) + " " + last
    limited = bool(reset_at) or bool(result and result.get("is_error") and LIMIT_RE.search(text))
    if is_agy(model) and not reset_at and (limited or (result or {}).get("is_error")):
        reset_at = agy_exhausted_reset(agy_usage(), group=agy_quota_group(model))
        limited = limited or bool(reset_at)
    report = {
        "session": n, "rc": p.returncode, "model": model, "model_mismatch": mismatch or (is_agy(model) and not saw_init),
        "limited": limited, "reset_at": clamp_reset(reset_at), "over_budget": over_budget,
        "progressed": (after != before) if is_agy(model) else git_head() != before, "result": result,
        "duration_hint": "see result.duration_ms", "log": str(path), "pause": pause,
    }
    log(f"session {n} ended model={model} rc={p.returncode} progressed={report['progressed']} "
        f"limited={limited} result={result.get('subtype') if result else 'missing'}")
    (ROOT / "last-result.json").write_text(json.dumps(report, indent=2))
    return report


LAST_WINDOWS: dict = {}


def clamp_reset(t: object, now: float | None = None) -> float | None:
    """A provider reset time as a sane epoch (15 min .. 8 days ahead), or None if absent/unusable."""
    now = time.time() if now is None else now
    try:
        t = float(t)  # type: ignore[arg-type]
    except (TypeError, ValueError, OverflowError):
        return None
    if t != t or t in (float("inf"), float("-inf")):
        return None
    return min(max(t, now + 900), now + 8 * DAY)


def probe(model: str) -> tuple[bool, str]:
    if is_agy(model):
        return probe_agy(model)
    try:
        p = subprocess.run(["claude", "-p", "Reply exactly ok", "--model", model,
                            "--effort", "low", "--max-turns", "1", "--output-format", "stream-json",
                            "--verbose"],
                           cwd=REPO, env=env(model), capture_output=True, text=True,
                           timeout=min(180, seconds_left(RUN_UNTIL)))
        result = None
        for line in p.stdout.splitlines():
            d = parse_event(line)
            if not d:
                continue
            if unapproved_model(d, model):
                return False, "probe reported an unapproved model"
            if d.get("type") == "result":
                result = d
            w = windows(d)
            if w:
                LAST_WINDOWS[model] = w
        ok = p.returncode == 0 and bool(result) and not result.get("is_error") and result.get("subtype") == "success"
        return ok, (str((result or {}).get("result", "")) + p.stderr[-300:])
    except (OSError, subprocess.TimeoutExpired) as exc:
        return False, type(exc).__name__


def probe_agy(model: str) -> tuple[bool, str]:
    usage = agy_usage()
    reset = agy_exhausted_reset(usage, group=agy_quota_group(model))
    if reset:
        return False, f"agy {agy_quota_group(model)} quota exhausted until {time.strftime('%m-%d %H:%M', time.localtime(reset))}"
    fine, why, retry = agy_paced(model, usage)
    if not fine:
        return False, f"daily share: {why}; resumes {time.strftime('%m-%d %H:%M', time.localtime(retry))}"
    try:
        ensure_bus()
        p = subprocess.run(jail(["agy", "-p", "Reply exactly ok", *agy_args(model)]), cwd=AGY_HOME, env=env(model),
                           capture_output=True, text=True, timeout=max(1, min(180, seconds_left(RUN_UNTIL))))
    except (OSError, RuntimeError, subprocess.TimeoutExpired) as exc:
        return False, type(exc).__name__
    result, saw_init = None, False
    for line in p.stdout.splitlines():
        d = parse_event(line)
        if not d:
            continue
        verdict = agy_event(d, model, saw_init)
        if verdict == "init":
            saw_init = True
        elif verdict == "result":
            result = agy_result(d)
        elif verdict:
            return False, f"probe: {verdict}"
    ok = p.returncode == 0 and saw_init and bool(result) and not result["is_error"]
    return ok, (str((result or {}).get("result", "")) + p.stderr[-300:])


def fallback_sessions_today(model: str) -> int:
    today = time.strftime("%Y-%m-%d")
    log_path = ROOT / "driver.log"
    if not log_path.exists():
        return 0
    return sum(1 for l in log_path.read_text().splitlines()
               if l.startswith(today) and " started " in l and f" {model} " in l)


def pick_model(cooldown: dict, notes: list | None = None) -> str | None:
    """First model in CHAIN that is off cooldown, within budget and answers a probe."""
    for model, _ in CHAIN:
        if cooldown.get(model, 0) > time.time():
            continue
        if fallback_capped(model):
            if notes is not None:
                notes.append(f"{model}: {FALLBACK_SESSIONS_PER_DAY} sessions today already")
            continue
        if is_claude(model) and via_proxy(model):
            w = claude_usage()
            if w:
                LAST_WINDOWS[model] = w
            stale = LAST_WINDOWS.get(model) or {}
            LAST_WINDOWS[model] = {k: v for k, v in stale.items() if not v[1] or v[1] > time.time()}
            fine, why, retry = budget_ok(LAST_WINDOWS.get(model), model=model)
            if not fine:  # don't spend a probe on an account that is over its paced share
                cooldown[model] = retry
                log(f"budget: {model} paused until {time.strftime('%m-%d %H:%M', time.localtime(retry))} ({why})")
                if notes is not None:
                    notes.append(f"{model}: {why}, resumes {time.strftime('%a %H:%M', time.localtime(retry))}")
                continue
        ok, txt = probe(model)
        if ok and is_claude(model):
            fine, why, retry = budget_ok(LAST_WINDOWS.get(model), model=model)
            if not fine:
                cooldown[model] = retry
                log(f"budget: {model} paused until {time.strftime('%m-%d %H:%M', time.localtime(retry))} ({why})")
                if notes is not None:
                    notes.append(f"{model}: {why}, resumes {time.strftime('%a %H:%M', time.localtime(retry))}")
                continue
        if ok:
            return model
        reset = agy_exhausted_reset(agy_usage(), group=agy_quota_group(model)) if is_agy(model) else None
        wait = (reset - time.time()) if reset else (3600 if LIMIT_RE.search(txt) else 900)
        wait = max(900, wait)
        cooldown[model] = time.time() + wait
        log(f"probe failed for {model}; cooldown {int(wait) // 60} min :: {txt[:160]!r}")
    return None


def fallback_capped(model: str) -> bool:
    """Per-day session cap for proxy fallbacks without a utilization signal. agy reports its own
    quota and the owner exempted it from local allowances, so it is never capped here."""
    return (not is_claude(model) and not is_agy(model) and FALLBACK_SESSIONS_PER_DAY > 0
            and fallback_sessions_today(model) >= FALLBACK_SESSIONS_PER_DAY)


def main() -> None:
    ROOT.mkdir(parents=True, exist_ok=True)
    with (ROOT / "driver.lock").open("w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        state = ROOT / "state.json"
        n = json.loads(state.read_text()).get("sessions", 0) if state.exists() else 0
        idle = 0
        cooldown: dict[str, float] = {}
        current = None
        none_notified = False
        if any(is_agy(m) for m, _ in CHAIN) and RUN_UNTIL is None:
            notify("agy is in the model chain but PTS_HARDENING_UNTIL is unset; refusing to start without a deadline.")
            return
        proxy_budget = (f"{FALLBACK_SESSIONS_PER_DAY} sessions/day" if FALLBACK_SESSIONS_PER_DAY > 0
                        else "no local session cap")
        until = time.strftime(" until %a %d %b %H:%M", time.localtime(RUN_UNTIL)) if RUN_UNTIL else ""
        notify("Hardening driver started: " + " -> ".join(f"{m} ({effort(m)})" for m, _ in CHAIN) +
               f", {MAX_TURNS} turns/session; proxy budget: {proxy_budget}{until}")
        while seconds_left(RUN_UNTIL) and not complete():
            if (ROOT / "PAUSE").exists():
                pause_for(60)
                continue
            notes: list = []
            try:
                model = pick_model(cooldown, notes)
            except Exception as exc:  # never let one bad probe/usage reply kill the driver
                log(f"model selection failed: {type(exc).__name__}: {str(exc)[:200]!r}; retrying in 15 min")
                pause_for(900)
                continue
            remaining = seconds_left(RUN_UNTIL)
            if not remaining:
                break
            if not model:
                if not none_notified:
                    notify("Paused for budget/limits: " + "; ".join(notes or ["all models limited"]) +
                           ". Checkpoint kept; rechecking in up to 30 minutes.")
                    none_notified = True
                pause_for(1800)
                continue
            none_notified = False
            if model != current:
                if current is not None:
                    notify(f"Switching model: {current} -> {model}")
                current = model
            n += 1
            state.write_text(json.dumps({"sessions": n, "model": model}))
            try:
                r = run_once(n, model, timeout=min(session_timeout(model), remaining))
            except Exception as exc:  # fail closed: an unexpected error pauses rather than crash-looping
                (ROOT / "PAUSE").touch()
                notify(f"Paused: session {n} ({model}) raised {type(exc).__name__}: {str(exc)[:200]!r}. "
                       "Checkpoint kept; no further inference started.")
                continue
            if not seconds_left(RUN_UNTIL):
                break
            if r.get("pause"):
                (ROOT / "PAUSE").touch()
                notify(f"Paused: {r['pause']}. No further inference started.")
                continue
            if r["model_mismatch"]:
                (ROOT / "PAUSE").touch()
                notify("Paused: a model outside the approved chain was reported. No further inference started.")
                continue
            if r.get("over_budget"):
                if is_agy(model):
                    fine, why, retry = agy_paced(model, agy_usage())
                else:
                    fine, why, retry = budget_ok(LAST_WINDOWS.get(model, {}), model=model)
                cooldown[model] = retry if not fine else time.time() + 1800
                notify(f"{model} reached its share ({why}); session stopped, paused until "
                       f"{time.strftime('%a %H:%M', time.localtime(cooldown[model]))}.")
                continue
            if r["limited"]:
                until = clamp_reset(r["reset_at"]) or time.time() + 3600
                cooldown[model] = until
                log(f"{model} limited; cooldown until {time.strftime('%m-%d %H:%M', time.localtime(until))}")
                continue
            idle = 0 if r["progressed"] else idle + 1
            if idle >= 3:
                notify("Three sessions without commits; checkpoint retained, retrying in one hour.")
                pause_for(3600)
                idle = 0
            elif r["rc"] and not r["progressed"] and (r["result"] or {}).get("subtype") != "error_max_turns":
                pause_for(900)
            else:
                pause_for(20)
        if not seconds_left(RUN_UNTIL):
            notify("Authorized run window ended. Checkpoint kept; driver exiting.")
        elif TASK_SCOPE:
            notify("Scoped work complete (" + ", ".join(TASK_SCOPE) + "); driver exiting.")
        else:
            notify("All hardening tasks checked and HARDENING_DONE present; driver exiting.")


if __name__ == "__main__":
    def _term(signum, frame):  # stop the session group and bus proxy when systemd or a user stops us
        raise SystemExit(128 + signum)
    signal.signal(signal.SIGTERM, _term)
    try:
        main()
    finally:
        stop_bus()
