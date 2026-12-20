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
