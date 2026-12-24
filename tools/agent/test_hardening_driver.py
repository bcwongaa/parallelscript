"""Offline regression tests of model policy and stop/event handling."""
import importlib.util
import json
from pathlib import Path
import sys
import unittest

HERE = Path(__file__).parent
sys.path.insert(0, str(HERE))
spec = importlib.util.spec_from_file_location("hardening_driver", HERE / "hardening_driver.py")
assert spec is not None and spec.loader is not None
driver = importlib.util.module_from_spec(spec)
spec.loader.exec_module(driver)


class HardeningDriverTests(unittest.TestCase):
    def test_only_owner_model_can_be_selected(self):
        args = driver.cmd()
        self.assertEqual(args[args.index("--model") + 1], "claude-opus-5-5")
        self.assertEqual(args[args.index("--effort") + 1], "xhigh")
        self.assertNotIn("--fallback-model", args)
        self.assertEqual(args[args.index("--max-turns") + 1], "500")
        agents = json.loads(args[args.index("--agents") + 1])
        self.assertEqual(len(agents), 2)
        self.assertTrue(all(a["model"] == "claude-opus-5-5" for a in agents.values()))

    def test_fallback_chain_and_per_model_session(self):
        self.assertEqual([m for m, _ in driver.CHAIN], ["claude-opus-5-5", "gpt-6.2-sol", "grok-4.7"])
        for model, proxy in driver.CHAIN:
            args = driver.cmd(model)
            self.assertEqual(args[args.index("--model") + 1], model)
            self.assertIn(f"running as {model}", args[2])
            self.assertTrue(all(a["model"] == model for a in json.loads(args[args.index("--agents") + 1]).values()))
            e = driver.env(model)
            self.assertEqual("ANTHROPIC_BASE_URL" in e, proxy)
            self.assertEqual(e["CLAUDE_CODE_SUBAGENT_MODEL"], model)
        self.assertIsNone(driver.unapproved_model({"message": {"model": "grok-4.7"}}, "grok-4.7"))
        self.assertIsNone(driver.unapproved_model({"message": {"model": "grok-4.7-build"}}, "grok-4.7"))
        self.assertEqual(driver.unapproved_model({"message": {"model": "grok-4.70"}}, "grok-4.7"), "grok-4.70")
        self.assertEqual(driver.unapproved_model({"message": {"model": "claude-opus-5-5"}}, "grok-4.7"), "claude-opus-5-5")

    def test_rejected_rate_limit_event_sets_cooldown(self):
        ev = {"type": "rate_limit_event", "rate_limit_info": {"status": "rejected", "resetsAt": 1792656000}}
        self.assertEqual(driver.limit_reset(ev), 1792656000.0)
        self.assertIsNone(driver.limit_reset({"type": "rate_limit_event", "rate_limit_info": {"status": "allowed"}}))

    def test_result_event_does_not_depend_on_json_key_order(self):
        raw = '{"duration_ms": 10, "subtype": "success", "type": "result", "result": "ok"}'
        self.assertEqual(driver.parse_event(raw)["type"], "result")

    def test_warnings_are_not_parsed_as_events(self):
        self.assertIsNone(driver.parse_event("warning: connector unavailable"))
        self.assertIsNone(driver.parse_event("[]"))

    def test_synthetic_cli_error_is_not_an_inference_model(self):
        event = {"type": "assistant", "message": {"model": "<synthetic>", "content": [
            {"type": "text", "text": "API Error: This content was flagged for possible cybersecurity risk."}]}}
        self.assertIsNone(driver.unapproved_model(event))
        self.assertTrue(driver.is_content_refusal(event))

    def test_actual_different_model_still_stops_run(self):
        event = {"type": "assistant", "message": {"model": "gpt-6.1-sol"}}
        self.assertEqual(driver.unapproved_model(event), "gpt-6.1-sol")
        self.assertIsNone(driver.unapproved_model({"type": "assistant", "message": {"model": "claude-opus-5-5"}}))

    def test_content_refusal_is_separate_from_other_synthetic_errors(self):
        event = {"type": "assistant", "message": {"model": "<synthetic>", "content": [
            {"type": "text", "text": "API Error: temporarily unavailable"}]}}
        self.assertIsNone(driver.unapproved_model(event))
        self.assertFalse(driver.is_content_refusal(event))

    def test_historical_done_does_not_stop_new_phase(self):
        self.assertEqual(driver.DONE.name, "HARDENING_DONE")
        self.assertTrue(driver.has_open_tasks("- [x] H01\n  - [ ] H02a"))
        self.assertFalse(driver.has_open_tasks("- [x] H01\n- [x] H02\n"))

    def test_one_task_per_session_and_explicit_subagents(self):
        self.assertIn("first unchecked ([ ]) unblocked task", driver.PROMPT)
        self.assertIn("Never split a remainder again", driver.PROMPT)
        self.assertFalse(driver.has_open_tasks("- [x] H01\n  - [~] H09b5c deferred\n"))
        self.assertIn("-p 4 -parallel 4", driver.PROMPT)
        self.assertIn("NEVER wait or poll for GitHub CI", driver.PROMPT)
        self.assertNotIn("Verify exact\nSHA CI", driver.PROMPT)
        self.assertEqual(set(driver.AGENTS), {"reproducer", "reviewer"})
        self.assertIn("reproducer and reviewer subagents", driver.PROMPT)
        self.assertTrue(driver.VIA_PROXY)  # owner 2026-12-08: Claude via CLIProxyAPI accounts
        self.assertIn("Historical docs/agent/DONE", driver.PROMPT)


class OverrideTests(unittest.TestCase):
    def test_env_restricts_chain(self):
        import os, subprocess, sys
        code = ("import sys; sys.path.insert(0, %r); import hardening_driver as h; "
                "print(h.MODEL, [m for m, _ in h.CHAIN], h.VIA_PROXY)") % str(HERE)
        out = subprocess.run([sys.executable, "-c", code], capture_output=True, text=True,
                             env={**os.environ, "PTS_HARDENING_MODELS": "grok-4.7"}).stdout.strip()
        self.assertEqual(out, "grok-4.7 ['grok-4.7'] True")
        self.assertIn("never pass \"fable\"", driver.PROMPT.lower())

    def test_grok_account_override_pins_the_work_and_review(self):
        chain = driver.model_chain("grok-bryan/grok-4.7")
        self.assertEqual(chain, [("grok-bryan/grok-4.7", True)])
        model = chain[0][0]
        self.assertTrue(all(a["model"] == model for a in driver.agents(model).values()))
        event = lambda model: {"message": {"model": model}}
        self.assertIsNone(driver.unapproved_model(event("grok-4.7-build"), model))
        self.assertIsNone(driver.unapproved_model(event(model), model))
        self.assertEqual(driver.unapproved_model(event("another/grok-4.7"), model), "another/grok-4.7")
        self.assertEqual(driver.unapproved_model(event("claude-opus-5-5"), model), "claude-opus-5-5")
        with self.assertRaises(ValueError):
            driver.model_chain("grok-bryan/gpt-6.2-sol")

    def test_zero_session_cap_means_uncapped(self):
        from unittest.mock import patch
        with patch.object(driver, "CHAIN", [("grok-bryan/grok-4.7", True)]), \
                patch.object(driver, "FALLBACK_SESSIONS_PER_DAY", 0), \
                patch.object(driver, "fallback_sessions_today", return_value=3), \
                patch.object(driver, "probe", return_value=(True, "ok")):
            self.assertEqual(driver.pick_model({}), "grok-bryan/grok-4.7")

    def test_bounded_run_ends_at_deadline_or_when_scope_is_done(self):
        self.assertEqual(driver.seconds_left(101, now=100), 1)
        self.assertEqual(driver.seconds_left(99, now=100), 0)
        self.assertFalse(driver.scoped_tasks_open("- [x] **H18.**\n- [ ] **H20.**", ("H18",)))
        self.assertTrue(driver.scoped_tasks_open("- [ ] **H18 Corpus.**", ("H18",)))
        prompt = driver.work_prompt("grok-bryan/grok-4.7", ("H18", "H19"))
        self.assertIn("H18, H19", prompt)
        self.assertIn("Do not retry provider-refused work", prompt)
        self.assertNotIn("run each fresh", prompt)


class ClaudeAccountAndAgyTests(unittest.TestCase):
    """Owner 2026-12-24: claude-bryan Opus 5.6 via CLIProxyAPI and agy Opus 5.5 High until 25 Dec 15:00 HKT."""
    CHAIN = "claude-bryan/claude-opus-5-6,agy/claude-opus-5-5-high"

    def test_chain_keeps_requested_order_and_pins_accounts(self):
        chain = driver.model_chain(self.CHAIN)
        self.assertEqual(chain, [("claude-bryan/claude-opus-5-6", True), ("agy/claude-opus-5-5-high", False)])
        for bad in ("claude-bryan/grok-4.7", "agy/claude-opus-9", "evil/claude-opus-5-6", "agy/grok-4.7"):
            with self.assertRaises(ValueError):
                driver.model_chain(bad)
        self.assertTrue(driver.is_claude("claude-bryan/claude-opus-5-6"))
        self.assertFalse(driver.is_claude("agy/claude-opus-5-5-high"))
        self.assertIsNone(driver.unapproved_model({"message": {"model": "claude-opus-5-6"}}, "claude-bryan/claude-opus-5-6"))
        self.assertEqual(driver.unapproved_model({"message": {"model": "claude-opus-5-5"}}, "claude-bryan/claude-opus-5-6"),
                         "claude-opus-5-5")

    def test_agy_runs_sandboxed_without_ai_credits(self):
        from unittest.mock import patch
        with patch.object(driver, "CHAIN", driver.model_chain(self.CHAIN)):
            args = driver.cmd("agy/claude-opus-5-5-high")
        home = str(Path.home())
        self.assertTrue(args[0].endswith("/pasta"))  # own network namespace
        fw = args[args.index("-c") + 1]
        self.assertIn("192.168.0.0/16", fw)
        self.assertIn("127.0.0.0/8", fw)
        i = args.index("agy")
        self.assertEqual(args[args.index("--model") + 1], "claude-opus-5-5-high")
        self.assertNotIn("--effort", args)  # the -high model fixes the effort
        self.assertEqual(json.loads(args[args.index("--settings") + 1]), {"useG1Credits": False})
        sandbox = args[args.index("bwrap"):i]
        self.assertEqual(sandbox[sandbox.index("--ro-bind") + 1:sandbox.index("--ro-bind") + 3], ["/", "/"])
        writable = [sandbox[k + 1] for k, a in enumerate(sandbox) if a == "--bind"]
        self.assertNotIn(str(driver.REPO), writable)           # never the owner's checkout
        self.assertNotIn(str(driver.AGY_HOME), writable)       # parent never mounted: children can't be swapped
        for src in (driver.AGY_REPO, driver.AGY_CACHE, driver.AGY_TMP):
            self.assertIn(str(src), writable)
        for src, dst in driver.AGY_STATE_MOUNTS.items():       # private agy state, not the host's ~/.gemini
            k = sandbox.index(str(driver.AGY_STATE / src))
            self.assertEqual(sandbox[k + 1], f"{home}/{dst}")
        for never in (home, f"{home}/.local", f"{home}/.cache/go-build", f"{home}/go", f"{home}/.config",
                      f"{home}/projects", f"{home}/.gemini"):
            self.assertNotIn(never, writable)
        tmpfs = [sandbox[k + 1] for k, a in enumerate(sandbox) if a == "--tmpfs"]
        self.assertIn("/run", tmpfs)
        self.assertIn(home, tmpfs)                             # empty home: no projects, keys or dotfiles
        self.assertLess(sandbox.index(home), sandbox.index(str(driver.AGY_REPO)))  # tmpfs before rebinds
        ro = [sandbox[k + 1] for k, a in enumerate(sandbox) if a == "--ro-bind"]
        self.assertFalse([r for r in ro if r.startswith((f"{home}/.hermes", f"{home}/.cli-proxy-api",
                                                         f"{home}/.ssh", f"{home}/projects", f"{home}/.claude"))])
        self.assertEqual(args[args.index("--chdir") + 1], str(driver.AGY_REPO))
        self.assertIn("-t", args[:args.index("--")])           # no inbound port forwarding from the host
        self.assertIn("--unshare-user", sandbox)
        self.assertIn("ALL", sandbox[sandbox.index("--cap-drop"):])
        prompt = args[args.index("-p") + 1]
        self.assertIn("ask_question", prompt)
        self.assertIn("running as agy/claude-opus-5-5-high", prompt)
        import os
        from unittest.mock import patch as p2
        with patch.object(driver, "CHAIN", driver.model_chain(self.CHAIN)), \
                p2.dict(os.environ, {"TMPDIR": "/home/x/.hermes/cache", "CLIPROXY_API_KEY": "k", "GH_TOKEN": "t",
                                     "FOO_AUTH": "a", "GOOGLE_APPLICATION_CREDENTIALS": "/x"}):
            e = driver.env("agy/claude-opus-5-5-high")
        self.assertFalse({"TMPDIR", "CLIPROXY_API_KEY", "GH_TOKEN", "ANTHROPIC_BASE_URL", "FOO_AUTH",
                          "GOOGLE_APPLICATION_CREDENTIALS"} & set(e))
        self.assertEqual(e["GOMAXPROCS"], "4")
        for k in ("GOCACHE", "GOMODCACHE", "GOPATH", "PTS_CACHE_DIR"):
            self.assertTrue(e[k].startswith(str(driver.AGY_CACHE)))

    def test_protected_paths_and_credits_fail_closed(self):
        import subprocess as sp
        from unittest.mock import patch
        out = lambda s: sp.CompletedProcess([], 0, s, "")
        calls = []
        def fake(argv, **kw):
            calls.append(argv)
            return out("pts/a.go\0tools/agent/x.py\0CLAUDE.md\0docs/sub/AGENTS.md\0.github/workflows/ci.yml\0"
                       if "diff" in argv else "")
        with patch.object(driver.subprocess, "run", side_effect=fake):
            self.assertEqual(driver.protected_changes("abc"),
                             [".github/workflows/ci.yml", "CLAUDE.md", "docs/sub/AGENTS.md", "tools/agent/x.py"])
        diff = next(c for c in calls if "diff" in c)
        self.assertIn("--no-renames", diff)
        self.assertIn("origin/main", diff)
        self.assertIn("core.fsmonitor=false", diff)
        self.assertIn("core.hooksPath=/dev/null", diff)
        with patch.object(driver.subprocess, "run", side_effect=lambda a, **k: out("pts/a.go\0" if "diff" in a else "")):
            self.assertEqual(driver.protected_changes("abc"), [])
        import tempfile
        with tempfile.TemporaryDirectory() as d:
            state = Path(d) / "state"
            f = state / "gemini" / "antigravity-cli" / "settings.json"
            f.parent.mkdir(parents=True)
            f.write_text('{"model": "x", "useG1Credits": false}')
            with patch.object(driver, "AGY_STATE", state):
                self.assertFalse(driver.credits_enabled())
                for on in ('{"useG1Credits":  true}', '{"useG1Credits": "true"}', '{"useG1Credits": 1}',
                           '{"useG1Cred\\u0069ts": true}', '{"a": [{"useG1Credits": true}]}', '{"useG1Credits": tru'):
                    f.write_text(on)
                    self.assertTrue(driver.credits_enabled(), on)
                f.write_text('{"useG1Credits": false}')
                other = state / "antigravity-config" / "x.json"
                other.parent.mkdir(parents=True)
                other.write_text('{"nested": {"useG1Credits": true}}')   # any private-state file counts
                self.assertTrue(driver.credits_enabled())
                other.unlink()
                f.unlink()
                f.symlink_to("/dev/zero")                      # planted link: fail closed, never read it
                self.assertTrue(driver.credits_enabled())

    def test_bind_sources_must_be_real_directories(self):
        import tempfile
        from unittest.mock import patch
        with tempfile.TemporaryDirectory() as d:
            home = Path(d) / "pts-agy"
            (home / "tmp").mkdir(parents=True)
            with patch.object(driver, "AGY_HOME", home):
                self.assertEqual(driver.checked_dir(home / "tmp"), str(home / "tmp"))
                (home / "tmp").rmdir()
                (home / "tmp").symlink_to(d)                   # the jail swapped tmp for a link to $HOME
                with self.assertRaises(RuntimeError):
                    driver.checked_dir(home / "tmp")

    def test_old_chains_keep_eight_hour_sessions_and_caps(self):
        from unittest.mock import patch
        with patch.object(driver, "CHAIN", driver.model_chain("claude-opus-5-5,grok-4.7")):
            self.assertEqual(driver.session_timeout("grok-4.7"), driver.SESSION_TIMEOUT)
            with patch.object(driver, "FALLBACK_SESSIONS_PER_DAY", 3), \
                    patch.object(driver, "fallback_sessions_today", return_value=3):
                self.assertTrue(driver.fallback_capped("grok-4.7"))
                self.assertFalse(driver.fallback_capped("agy/claude-opus-5-5-high"))

    def test_neon_draws_on_the_gemini_quota_group(self):
        from unittest.mock import patch
        chain = driver.model_chain("agy/gemini-4-neon-xhigh")
        self.assertEqual(chain, [("agy/gemini-4-neon-xhigh", False)])
        self.assertEqual(driver.effort("agy/gemini-4-neon-xhigh"), "xhigh")
        self.assertEqual(driver.effort("agy/claude-opus-5-5-high"), "high")
        with patch.object(driver, "CHAIN", chain):
            args = driver.cmd("agy/gemini-4-neon-xhigh")
            self.assertEqual(args[args.index("--model") + 1], "gemini-4-neon-xhigh")
            self.assertEqual(driver.session_timeout("agy/gemini-4-neon-xhigh"), driver.SESSION_TIMEOUT)
        usage = {"command": {"data": {"groups": [
            {"name": "Gemini Models", "buckets": [{"remaining_fraction": 0.9, "reset_time": "2026-12-27T15:00:16Z"}]},
            {"name": "Claude and GPT models", "buckets": [{"remaining_fraction": 0, "reset_time": "2026-12-27T15:05:40Z"}]}]}}}
        now = 1798080000.0
        self.assertIsNone(driver.agy_exhausted_reset(usage, now, group=driver.agy_quota_group("agy/gemini-4-neon-xhigh")))
        self.assertIsNotNone(driver.agy_exhausted_reset(usage, now, group=driver.agy_quota_group("agy/claude-opus-5-5-high")))
        reset = 1798383616.0                                   # weekly window ends 2026-12-27 23:00 HKT
        week = lambda left: {"command": {"data": {"groups": [{"name": "Gemini Models", "buckets": [
            {"window": "weekly", "remaining_fraction": left, "reset_time": "2026-12-27T15:00:16Z"}]}]}}}
        day4 = reset - driver.WEEK + 3 * driver.DAY + 3600     # day 4: 4/7 = 57% allowed
        self.assertTrue(driver.agy_paced("agy/gemini-4-neon-xhigh", week(0.9), day4)[0])
        ok, why, retry = driver.agy_paced("agy/gemini-4-neon-xhigh", week(0.4), day4)   # 60% used
        self.assertFalse(ok)
        self.assertEqual(retry, reset - driver.WEEK + 4 * driver.DAY + 60)   # day 5's share covers 60%
        self.assertTrue(driver.agy_paced("agy/claude-opus-5-5-high", week(0.0), day4)[0])  # owner exemption
        self.assertTrue(driver.agy_paced("agy/gemini-4-neon-xhigh", {"junk": 1}, day4)[0])

    def test_agy_events_normalise_to_driver_results(self):
        model = "agy/claude-opus-5-5-high"
        init = {"event": "init", "init": {"model": "claude-opus-5-5-high"}}
        self.assertEqual(driver.agy_event(init, model, False), "init")
        self.assertIn("before model confirmation", driver.agy_event({"event": "step_update"}, model, False))
        self.assertIn("before model confirmation", driver.agy_event({"event": "whatever"}, model, False))
        self.assertEqual(driver.agy_event({"event": "step_update"}, model, True), "")
        self.assertEqual(driver.agy_event({"event": "result", "result": {}}, model, True), "result")
        self.assertIn("unapproved", driver.agy_event({"event": "init", "init": "x"}, model, False))
        for junk in ({"event": "result", "result": "x"}, {"event": "result", "result": [1]}, {"event": "result"}):
            r = driver.agy_result(junk)                        # jail-injectable lines never raise
            self.assertTrue(r["is_error"])
        for t in ("x", None, [1], 10 ** 400, float("nan"), float("inf")):
            self.assertIsNone(driver.clamp_reset(t))
        self.assertEqual(driver.clamp_reset(1e30, now=1000.0), 1000.0 + 8 * driver.DAY)
        self.assertEqual(driver.clamp_reset(0, now=1000.0), 1900.0)
        self.assertIsNone(driver.agy_mismatch(init, "agy/claude-opus-5-5-high"))
        self.assertEqual(driver.agy_mismatch({"event": "init", "init": {}}, "agy/claude-opus-5-5-high"), "<missing>")
        self.assertEqual(driver.agy_mismatch({"event": "init", "init": {"model": "gemini-4-neon-high"}},
                                             "agy/claude-opus-5-5-high"), "gemini-4-neon-high")
        ok = driver.agy_result({"event": "result", "result": {"status": "SUCCESS", "response": "SESSION_RESULT: x"}})
        self.assertEqual((ok["subtype"], ok["is_error"]), ("success", False))
        err = driver.agy_result({"event": "result", "result": {"status": "ERROR", "error": "429 RESOURCE_EXHAUSTED"}})
        self.assertTrue(err["is_error"])
        self.assertTrue(driver.LIMIT_RE.search(err["result"]))
        self.assertFalse(driver.is_content_refusal(err))
        refused = driver.agy_result({"event": "result", "result": {
            "status": "ERROR", "error": "This content was flagged for possible cybersecurity risk."}})
        self.assertTrue(driver.is_content_refusal(refused))
        self.assertFalse(driver.is_content_refusal(ok))
        self.assertIsNone(driver.agy_result({"event": "step_update"}))

    def test_agy_reset_comes_from_its_exhausted_claude_bucket(self):
        usage = {"command": {"data": {"groups": [
            {"name": "Gemini Models", "buckets": [{"remaining_fraction": 0.0, "reset_time": "2026-12-27T15:00:16Z"}]},
            {"name": "Claude and GPT models", "buckets": [
                {"window": "weekly", "remaining_fraction": 0.5, "reset_time": "2026-12-27T15:05:40Z"},
                {"window": "5h", "remaining_fraction": 0.0, "reset_time": "2026-12-24T05:00:00Z"}]}]}}}
        self.assertEqual(driver.agy_exhausted_reset(usage, now=1798080000.0), 1798088400.0 + 60)
        self.assertEqual(driver.agy_exhausted_reset(usage, now=1798090000.0), 1798090000.0 + 900)  # stale reset
        for bad in (None, [], {"command": None}, {"command": {"data": {"groups": [None, {"name": "claude",
                    "buckets": [None, {"remaining_fraction": None}, "x"]}]}}}):
            self.assertIsNone(driver.agy_exhausted_reset(bad))
        usage["command"]["data"]["groups"][1]["buckets"][1]["remaining_fraction"] = 0.2
        self.assertIsNone(driver.agy_exhausted_reset(usage))

    def test_agy_is_not_paced_and_fallback_sessions_are_shorter(self):
        from unittest.mock import patch
        chain = driver.model_chain(self.CHAIN)
        with patch.object(driver, "CHAIN", chain), patch.object(driver, "FALLBACK_SESSIONS_PER_DAY", 0), \
                patch.object(driver, "claude_usage", return_value={"seven_day": (0.9, 2e9)}), \
                patch.object(driver, "agy_usage", return_value=None), \
                patch.object(driver, "probe", return_value=(True, "ok")) as probe:
            cooldown: dict = {}
            self.assertEqual(driver.pick_model(cooldown), "agy/claude-opus-5-5-high")
            self.assertIn("claude-bryan/claude-opus-5-6", cooldown)
            probe.assert_called_once_with("agy/claude-opus-5-5-high")  # no Claude probe over its share
            self.assertEqual(driver.session_timeout("claude-bryan/claude-opus-5-6"), driver.SESSION_TIMEOUT)
            self.assertEqual(driver.session_timeout("agy/claude-opus-5-5-high"), driver.FALLBACK_SESSION_TIMEOUT)


class BudgetTests(unittest.TestCase):
    def test_owner_caps_2026_12_08(self):
        self.assertEqual(driver.OPUS_WEEKLY_CAP, 0.80)
        self.assertEqual(driver.OPUS_FIVE_HOUR_START, 0.75)
        reset = 1_000_000_000.0
        now = reset - 3600  # last day: full cap
        ok, _, _ = driver.budget_ok({"seven_day": (0.79, reset), "five_hour": (0.74, now + 600)}, now)
        self.assertTrue(ok)
        ok, why, retry = driver.budget_ok({"seven_day": (0.80, reset), "five_hour": (0.1, now + 600)}, now)
        self.assertFalse(ok)
        self.assertGreaterEqual(retry, reset)
        ok, why, _ = driver.budget_ok({"seven_day": (0.2, reset), "five_hour": (0.75, now + 600)}, now)
        self.assertFalse(ok)
        self.assertIn("5-hour", why)

    def test_daily_share_pacing_2026_12_16(self):
        """Owner: "do not one shot the usage": day d of the week allows d/7 of the 80% cap."""
        reset = 1_000_000_000.0
        start = reset - driver.WEEK
        self.assertAlmostEqual(driver.weekly_allowance(reset, start + 3600), 0.80 / 7)
        self.assertAlmostEqual(driver.weekly_allowance(reset, start + 2 * driver.DAY + 60), 0.80 * 3 / 7)
        self.assertAlmostEqual(driver.weekly_allowance(reset, reset - 60), 0.80)
        now = start + 3600  # day 1: 11.4% allowed
        ok, why, retry = driver.budget_ok({"seven_day": (0.12, reset), "five_hour": (0.1, now)}, now)
        self.assertFalse(ok)
        self.assertEqual(retry, start + driver.DAY + 60)  # day 2's share (22.9%) covers 12%
        ok, _, _ = driver.budget_ok({"seven_day": (0.10, reset), "five_hour": (0.1, now)}, now)
        self.assertTrue(ok)

    def test_owner_daily_share_exemption_2026_12_24(self):
        """quota-router.json daily_share_exempt_until lifts pacing for that account only; caps stay."""
        import tempfile
        from unittest.mock import patch
        with tempfile.TemporaryDirectory() as d:
            conf = Path(d) / "quota-router.json"
            conf.write_text(json.dumps({"accounts": {"f.json": {
                "name": "claude-bryan", "daily_share_exempt_until": "2026-12-25T16:00:00+08:00"}}}))
            exempt_until = 1798185600.0
            reset = exempt_until + 4 * driver.DAY
            now = exempt_until - 86400            # day 3 of the window: paced share 34.3%
            with patch.object(driver, "ROUTER_CONF", conf):
                m = "claude-bryan/claude-opus-5-6"
                self.assertTrue(driver.daily_share_exempt(m, now))
                self.assertFalse(driver.daily_share_exempt(m, exempt_until + 1))
                self.assertFalse(driver.daily_share_exempt("claude-otc/claude-opus-5-6", now))
                self.assertFalse(driver.daily_share_exempt("claude-opus-5-5", now))
                self.assertTrue(driver.budget_ok({"seven_day": (0.40, reset), "five_hour": (0.2, now)}, now, m)[0])
                self.assertFalse(driver.budget_ok({"seven_day": (0.80, reset), "five_hour": (0.2, now)}, now, m)[0])
                self.assertFalse(driver.budget_ok({"seven_day": (0.40, reset), "five_hour": (0.75, now)}, now, m)[0])
                self.assertFalse(driver.budget_ok({"seven_day": (0.40, reset), "five_hour": (0.2, now)}, now,
                                                  "claude-otc/claude-opus-5-6")[0])
                conf.write_text("{broken")
                self.assertFalse(driver.daily_share_exempt(m, now))

    def test_owner_removed_local_limits_until_deadline(self):
        from unittest.mock import patch
        now = 1798100000.0
        hot = {"seven_day": (0.95, now + 3 * driver.DAY), "five_hour": (0.99, now + 3600)}
        gem = {"command": {"data": {"groups": [{"name": "Gemini Models", "buckets": [
            {"window": "weekly", "remaining_fraction": 0.05, "reset_time": "2026-12-27T15:00:16Z"}]}]}}}
        m = "claude-bryan/claude-opus-5-6"
        with patch.object(driver, "NO_LOCAL_LIMITS", True), patch.object(driver, "RUN_UNTIL", now + 100):
            self.assertTrue(driver.budget_ok(hot, now, m)[0])
            self.assertFalse(driver.agy_paced("agy/gemini-4-neon-xhigh", gem, now)[0])  # Neon keeps its daily share
            with patch.object(driver.time, "time", return_value=now):
                self.assertIsNone(driver.over_caps(hot, m))
            self.assertFalse(driver.budget_ok(hot, now + 200, m)[0])      # past the deadline: caps return
        with patch.object(driver, "NO_LOCAL_LIMITS", True), patch.object(driver, "RUN_UNTIL", None):
            self.assertFalse(driver.budget_ok(hot, now, m)[0])            # never without a deadline
        with patch.object(driver, "NO_LOCAL_LIMITS", False), patch.object(driver, "RUN_UNTIL", now + 100):
            self.assertFalse(driver.budget_ok(hot, now, m)[0])

    def test_running_session_stop_reasons(self):
        self.assertIsNone(driver.over_caps({"seven_day": (0.5, 0), "five_hour": (0.5, 0)}))
        import time as _t
        day1_reset = _t.time() + driver.WEEK - 3600  # first day of the window
        self.assertIn("today's share", driver.over_caps({"seven_day": (0.2, day1_reset), "five_hour": (0.1, 0)}))
        self.assertIsNone(driver.over_caps({"seven_day": (0.05, day1_reset), "five_hour": (0.1, 0)}))
        self.assertIn("weekly", driver.over_caps({"seven_day": (0.81, 0), "five_hour": (0.1, 0)}))
        self.assertIn("5-hour", driver.over_caps({"seven_day": (0.1, 0), "five_hour": (0.76, 0)}))
        self.assertIsNone(driver.over_caps(None))

    def test_claude_goes_through_the_proxy_and_is_not_session_capped(self):
        self.assertTrue(driver.is_claude("claude-opus-5-5"))
        self.assertTrue(driver.via_proxy("claude-opus-5-5"))
        self.assertFalse(driver.is_claude("grok-4.7"))

    def test_windows_parsed_from_rate_limit_event(self):
        ev = {"type": "rate_limit_event", "rate_limit_info": {"unifiedWindows": {
            "five_hour": {"utilization": 0.2, "resetsAt": 5}, "seven_day": {"utilization": 0.4, "resetsAt": 9}}}}
        self.assertEqual(driver.windows(ev), {"five_hour": (0.2, 5.0), "seven_day": (0.4, 9.0)})


if __name__ == "__main__":
    unittest.main()
