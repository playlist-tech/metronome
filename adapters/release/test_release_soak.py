import io
import json
import os
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import release_soak

BASE = "https://metronome.example.test"
MERGE = "4efd073aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
DEPLOYED = "9b1c2d3eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
REPO = "playlist-tech/metronome"
MINUTE = 60


def parse_json(text, what):
    try:
        return json.loads(text)
    except json.JSONDecodeError as error:
        raise AssertionError(f"{what} is not valid JSON: {error}") from error


def read_json(path):
    with open(path) as handle:
        return parse_json(handle.read(), path)


def brief(labels=(), prs=None):
    return {
        "claim": {"run_id": "R9"},
        "item": {"ref": "#142", "title": "Add a thing", "labels": list(labels)},
        "prs": prs if prs is not None else [{"repo": REPO, "number": 12, "merge_commit": MERGE,
                                             "url": "https://github.com/playlist-tech/metronome/pull/12",
                                             "merged_at": "2026-12-12T08:00:00Z"}],
    }


class Instance:
    """A fake instance and GitHub: answers the probes and the compare API, and records what was asked."""

    def __init__(self, commit=DEPLOYED, health=200, ready=200, contained="ahead"):
        self.commit, self.health, self.ready, self.contained = commit, health, ready, contained
        self.asked = []

    def __call__(self, url, headers=None):
        return (*self.answer(url, headers), {})

    def answer(self, url, headers=None):
        self.asked.append(url)
        if url == BASE + "/healthz":
            return self.health, ({"status": "ok", "commit": self.commit} if self.health == 200 else None)
        if url == BASE + "/readyz":
            return self.ready, {"status": "ready" if self.ready == 200 else "unavailable"}
        if "/compare/" in url:
            if self.contained == "missing":
                return 404, {"message": "Not Found"}
            if self.contained == "error":
                return 500, None
            return 200, {"status": self.contained}
        raise AssertionError(url)


class SettingsTest(unittest.TestCase):
    def test_defaults(self):
        chosen = release_soak.settings({"METRONOME_PUBLIC_URL": BASE + "/"})
        self.assertEqual((chosen["soak"], chosen["base"], chosen["commit_repo"], chosen["opt_out_label"]),
                         ("30m", BASE, REPO, "manual-release"))

    def test_soak_is_configurable(self):
        chosen = release_soak.settings({"METRONOME_PUBLIC_URL": BASE, "METRONOME_PARAM_SOAK": "45m"})
        self.assertEqual(release_soak.minutes(chosen["soak"]), 45)

    def test_refuses_a_value_outside_its_pattern(self):
        with self.assertRaisesRegex(release_soak.SettingsError, "soak"):
            release_soak.settings({"METRONOME_PUBLIC_URL": BASE, "METRONOME_PARAM_SOAK": "30 minutes"})

    def test_needs_an_address(self):
        with self.assertRaisesRegex(release_soak.SettingsError, "healthz_url"):
            release_soak.settings({})


class PollTest(unittest.TestCase):
    """Each test drives the status command the way Metronome does: one process per poll, state in the run directory."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.release_file = os.path.join(self.dir.name, "release.json")
        self.env = {"METRONOME_PUBLIC_URL": BASE, "METRONOME_RELEASE_FILE": self.release_file,
                    "METRONOME_SOAK_STATE": os.path.join(self.dir.name, "state.json"),
                    "METRONOME_BRIEF": os.path.join(self.dir.name, "brief.json"), "GH_TOKEN": "t"}

    def poll(self, instance, now, item=None):
        with open(self.env["METRONOME_BRIEF"], "w") as handle:
            json.dump(item or brief(), handle)
        out = io.StringIO()
        with mock.patch.object(release_soak, "get_json", instance), redirect_stdout(out):
            release_soak.status(self.env, now=now)
        return out.getvalue().strip()

    def soak_through(self, instance, start, stop, item=None):
        """Polls every GRACE from `start` up to, not including, `stop`, each still soaking."""
        for now in range(start, stop, release_soak.GRACE):
            self.assertEqual(self.poll(instance, now, item), "running", now)

    def state(self):
        return read_json(self.env["METRONOME_SOAK_STATE"])

    def report(self):
        try:
            return read_json(self.release_file)
        except OSError:
            return None

    def test_deployed_item_is_signed_off_once_the_soak_passes(self):
        instance = Instance()
        self.soak_through(instance, 0, 29 * MINUTE)
        self.assertEqual(self.poll(instance, 29 * MINUTE), "running")
        self.assertIsNone(self.report())
        self.assertEqual(self.poll(instance, 30 * MINUTE), "succeeded")
        report = self.report()
        self.assertEqual(report["outcome"], "released")
        self.assertEqual(report["evidence"], BASE + "/healthz")
        self.assertIn(REPO + "#12", report["summary"])
        self.assertIn(DEPLOYED[:12], report["summary"])
        self.assertTrue(any(f"/compare/{MERGE}...{DEPLOYED}" in url for url in instance.asked))

    def test_every_item_whose_commit_is_deployed_is_signed_off(self):
        for number, merge in ((1, "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), (2, "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")):
            with self.subTest(number=number):
                self.setUp()
                pr = {"repo": REPO, "number": number, "merge_commit": merge}
                self.soak_through(Instance(), 0, 30 * MINUTE, brief(prs=[pr]))
                self.assertEqual(self.poll(Instance(), 30 * MINUTE, brief(prs=[pr])), "succeeded")
                self.assertEqual(self.report()["outcome"], "released")

    def test_the_deployed_commit_itself_counts_without_asking_github(self):
        instance = Instance(commit=MERGE)
        self.soak_through(instance, 0, 30 * MINUTE)
        self.assertEqual(self.poll(instance, 30 * MINUTE), "succeeded")
        self.assertFalse(any("/compare/" in url for url in instance.asked))

    def test_item_not_deployed_yet_stays_in_release(self):
        instance = Instance(contained="diverged")
        for now in (0, 40 * MINUTE, 119 * MINUTE):
            self.assertEqual(self.poll(instance, now), "running")
        self.assertIsNone(self.report())
        line = self.poll(instance, 121 * MINUTE)
        self.assertTrue(line.startswith("cancelled not deployed within 2h"), line)
        self.assertIsNone(self.report())

    def test_a_commit_github_does_not_know_is_not_deployed(self):
        instance = Instance(contained="missing")
        self.assertEqual(self.poll(instance, 0), "running")
        self.assertEqual(self.poll(instance, 31 * MINUTE), "running")
        self.assertIsNone(self.report())

    def test_one_undeployed_pull_request_holds_the_whole_item(self):
        other = "5555555ccccccccccccccccccccccccccccccccc"
        prs = [{"repo": REPO, "number": 1, "merge_commit": MERGE}, {"repo": REPO, "number": 2, "merge_commit": other}]
        instance = Instance()
        original = instance.__call__
        instance = mock.Mock(side_effect=lambda url, headers=None: (200, {"status": "behind"}, {}) if other in url
                             else original(url, headers))
        self.assertEqual(self.poll(instance, 0, brief(prs=prs)), "running")
        self.assertEqual(self.poll(instance, 31 * MINUTE, brief(prs=prs)), "running")
        self.assertIsNone(self.report())

    def test_failed_soak_reports_failed_with_the_reason_and_no_sign_off(self):
        self.soak_through(Instance(), 0, 10 * MINUTE)
        self.assertEqual(self.poll(Instance(ready=503), 10 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(ready=503), 15 * MINUTE), "succeeded")
        report = self.report()
        self.assertEqual(report["outcome"], "failed")
        self.assertIn("soak failed 15 minutes in", report["reason"])
        self.assertIn("/readyz answered HTTP 503", report["reason"])
        self.assertNotIn("summary", report)

    def test_healthz_down_during_the_soak_fails_it(self):
        self.poll(Instance(), 0)
        self.assertEqual(self.poll(Instance(health=503), 5 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(health=503), 10 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "failed")
        self.assertIn("/healthz answered HTTP 503", self.report()["reason"])

    def test_a_rollback_during_the_soak_fails_it(self):
        self.poll(Instance(), 0)
        self.assertEqual(self.poll(Instance(commit="7777777ddddddddddddddddddddddddddddddddd", contained="behind"),
                                   5 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "failed")
        self.assertIn("no longer contains", self.report()["reason"])

    def test_an_unhealthy_instance_before_the_soak_waits_instead_of_failing(self):
        self.assertEqual(self.poll(Instance(health=503), 0), "running")
        self.assertIsNone(self.report())

    def test_a_newer_rollout_restarts_the_soak(self):
        self.soak_through(Instance(), 0, 20 * MINUTE)
        newer = Instance(commit="8888888fffffffffffffffffffffffffffffffff")
        self.soak_through(newer, 20 * MINUTE, 50 * MINUTE)
        self.assertEqual(self.poll(newer, 50 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_opted_out_item_is_left_for_a_person(self):
        instance = Instance()
        self.assertEqual(self.poll(instance, 0, brief(labels=["Manual-Release"])), "succeeded")
        report = self.report()
        self.assertEqual(report["outcome"], "failed")
        self.assertIn("Left for a person", report["reason"])
        self.assertNotIn("summary", report)
        self.assertEqual(instance.asked, [])

    def test_opt_out_label_is_configurable(self):
        self.env["METRONOME_PARAM_OPT_OUT_LABEL"] = "schema-upgrade"
        self.assertEqual(self.poll(Instance(), 0, brief(labels=["schema-upgrade"])), "succeeded")
        self.assertEqual(self.report()["outcome"], "failed")
        self.setUp()
        self.env["METRONOME_PARAM_OPT_OUT_LABEL"] = "schema-upgrade"
        self.assertEqual(self.poll(Instance(), 0, brief(labels=["manual-release"])), "running")

    def test_a_pull_request_outside_the_image_repository_is_left_for_a_person(self):
        pr = {"repo": "playlist-tech/playlist-metronome", "number": 3, "merge_commit": MERGE}
        self.assertEqual(self.poll(Instance(), 0, brief(prs=[pr])), "succeeded")
        self.assertEqual(self.report()["outcome"], "failed")
        self.assertIn("cannot be checked here", self.report()["reason"])

    def test_a_missing_merge_commit_is_left_for_a_person(self):
        pr = {"repo": REPO, "number": 3, "merge_commit": ""}
        self.assertEqual(self.poll(Instance(), 0, brief(prs=[pr])), "succeeded")
        self.assertIn("no usable merge commit", self.report()["reason"])

    def test_an_unreadable_compare_waits_and_names_the_missing_token(self):
        del self.env["GH_TOKEN"]
        self.assertEqual(self.poll(Instance(contained="error"), 0), "running")
        line = self.poll(Instance(contained="error"), 121 * MINUTE)
        self.assertIn("could not tell", line)
        self.assertIn("no GitHub token", line)

    def test_a_recorded_report_clears_the_soak_so_a_rerun_starts_afresh(self):
        self.soak_through(Instance(), 0, 10 * MINUTE)
        self.poll(Instance(ready=503), 10 * MINUTE)
        self.poll(Instance(ready=503), 15 * MINUTE)
        os.remove(self.release_file)
        self.assertEqual(self.poll(Instance(), 31 * MINUTE), "running")
        self.assertIsNone(self.report())

    def test_a_polling_gap_longer_than_the_soak_keeps_soaking(self):
        self.assertEqual(self.poll(Instance(), 0), "running")
        self.assertEqual(self.poll(Instance(), 40 * MINUTE), "running")
        self.assertIsNone(self.report())
        self.soak_through(Instance(), 45 * MINUTE, 70 * MINUTE)
        self.assertEqual(self.poll(Instance(), 70 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_a_polling_gap_longer_than_the_grace_restarts_the_soak(self):
        self.soak_through(Instance(), 0, 25 * MINUTE)
        self.assertEqual(self.poll(Instance(), 31 * MINUTE), "running")
        self.soak_through(Instance(), 36 * MINUTE, 61 * MINUTE)
        self.assertEqual(self.poll(Instance(), 61 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_two_equal_outages_with_no_cadence_known_are_not_a_cadence(self):
        # Polled at 0, 40m and 80m: each 40m gap is an outage, so the soak restarts at 40m and again at 80m
        # instead of the second gap passing as a cadence that exempts it.
        self.assertEqual(self.poll(Instance(), 0), "running")
        self.assertEqual(self.poll(Instance(), 40 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(), 80 * MINUTE), "running")
        self.assertIsNone(self.report())
        state = self.state()
        self.assertEqual(state["soak_started"], 80 * MINUTE)
        self.assertNotIn("poll_interval", state)
        # A third equal outage does not pass either.
        self.assertEqual(self.poll(Instance(), 120 * MINUTE), "running")
        self.assertIsNone(self.report())

    def test_a_steady_poll_longer_than_the_grace_reaches_released(self):
        # The first gap has no cadence to compare with, so the soak restarts once, at 6m, and passes 30m later.
        for now in range(0, 36 * MINUTE, 6 * MINUTE):
            self.assertEqual(self.poll(Instance(), now), "running", now)
        self.assertEqual(self.poll(Instance(), 36 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_a_steady_poll_longer_than_half_the_soak_reaches_released(self):
        # soak=15m on a steady 10m poll: the first gap restarts the soak once (no cadence yet), the second repeats it
        # and is learned as the cadence, so the soak is not restarted again and passes at 30m.
        self.env["METRONOME_PARAM_SOAK"] = "15m"
        for now in range(0, 30 * MINUTE, 10 * MINUTE):
            self.assertEqual(self.poll(Instance(), now), "running", now)
        self.assertEqual(self.state()["poll_interval"], 10 * MINUTE)
        self.assertEqual(self.state()["soak_started"], 10 * MINUTE)
        self.assertEqual(self.poll(Instance(), 30 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_the_documented_10m_poll_over_the_30m_soak_reaches_released(self):
        for now in range(0, 40 * MINUTE, 10 * MINUTE):
            self.assertEqual(self.poll(Instance(), now), "running", now)
            if now >= 20 * MINUTE:
                self.assertEqual(self.state()["soak_started"], 10 * MINUTE, now)
        self.assertEqual(self.poll(Instance(), 40 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_an_outage_after_a_steady_long_poll_still_restarts_the_soak(self):
        self.env["METRONOME_PARAM_SOAK"] = "15m"
        for now in range(0, 30 * MINUTE, 10 * MINUTE):
            self.poll(Instance(), now)
        # 25m unobserved is over twice the learned 10m cadence: one green poll after it does not sign off.
        self.assertEqual(self.poll(Instance(), 55 * MINUTE), "running")
        self.assertIsNone(self.report())
        self.assertEqual(self.state()["soak_started"], 55 * MINUTE)

    def test_a_poll_cadence_seen_before_the_deploy_soaks_without_a_restart(self):
        self.assertEqual(self.poll(Instance(contained="behind"), 0), "running")
        for now in range(10 * MINUTE, 40 * MINUTE, 10 * MINUTE):
            self.assertEqual(self.poll(Instance(), now), "running", now)
        self.assertEqual(self.poll(Instance(), 40 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_a_gap_well_beyond_a_long_poll_cadence_restarts_the_soak(self):
        for now in range(0, 30 * MINUTE, 6 * MINUTE):
            self.assertEqual(self.poll(Instance(), now), "running", now)
        # 13m after a 6m cadence: the soak, started again at 6m, restarts here at 37m.
        self.assertEqual(self.poll(Instance(), 37 * MINUTE), "running")
        for now in range(43 * MINUTE, 67 * MINUTE, 6 * MINUTE):
            self.assertEqual(self.poll(Instance(), now), "running", now)
        self.assertEqual(self.poll(Instance(), 67 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_a_bad_probe_after_a_polling_gap_gets_the_grace_from_the_restart(self):
        self.poll(Instance(), 0)
        self.assertEqual(self.poll(Instance(ready=503), 40 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(ready=503), 45 * MINUTE), "succeeded")
        self.assertIn("soak failed 5 minutes in", self.report()["reason"])

    def test_a_rollback_after_a_polling_gap_still_fails_the_soak(self):
        self.poll(Instance(), 0)
        self.assertEqual(self.poll(Instance(commit="7777777ddddddddddddddddddddddddddddddddd", contained="behind"),
                                   40 * MINUTE), "succeeded")
        self.assertIn("no longer contains", self.report()["reason"])

    def test_a_single_failed_probe_during_the_soak_is_within_the_grace(self):
        self.poll(Instance(), 0)
        self.poll(Instance(), 1 * MINUTE)
        self.assertEqual(self.poll(Instance(health=0), 2 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(ready=503), 3 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(health=503), 4 * MINUTE), "running")
        self.assertIsNone(self.report())
        self.assertEqual(self.poll(Instance(), 5 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(ready=503), 9 * MINUTE), "running")
        self.soak_through(Instance(), 10 * MINUTE, 30 * MINUTE)
        self.assertEqual(self.poll(Instance(), 30 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_bad_health_sustained_past_the_grace_fails_the_soak(self):
        self.poll(Instance(), 0)
        self.poll(Instance(), 1 * MINUTE)
        for minute in range(2, 6):
            self.assertEqual(self.poll(Instance(ready=503), minute * MINUTE), "running")
        self.assertEqual(self.poll(Instance(health=0), 6 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "failed")
        self.assertIn("/healthz answered no response", self.report()["reason"])

    def test_a_503_while_a_newer_rollout_lands_restarts_the_soak(self):
        self.soak_through(Instance(), 0, 11 * MINUTE)
        self.assertEqual(self.poll(Instance(health=503), 11 * MINUTE), "running")
        newer = Instance(commit="8888888fffffffffffffffffffffffffffffffff")
        self.soak_through(newer, 12 * MINUTE, 41 * MINUTE)
        self.assertEqual(self.poll(newer, 41 * MINUTE), "running")
        self.assertEqual(self.poll(newer, 42 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_deploy_wait_does_not_cancel_a_soak_when_healthz_reports_no_commit(self):
        self.env["METRONOME_PARAM_SOAK"] = "3h"
        self.soak_through(Instance(), 0, 121 * MINUTE)
        self.assertEqual(self.poll(Instance(commit=""), 121 * MINUTE), "running")
        self.soak_through(Instance(), 125 * MINUTE, 180 * MINUTE)
        self.assertEqual(self.poll(Instance(), 180 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")

    def test_deploy_wait_does_not_cancel_a_soak_when_a_newer_rollout_cannot_be_compared(self):
        self.env["METRONOME_PARAM_SOAK"] = "3h"
        self.soak_through(Instance(), 0, 121 * MINUTE)
        newer = Instance(commit="8888888fffffffffffffffffffffffffffffffff", contained="error")
        self.assertEqual(self.poll(newer, 121 * MINUTE), "running")
        self.assertIsNone(self.report())

    def test_a_soak_that_cannot_be_judged_for_deploy_wait_asks_the_owner(self):
        del self.env["GH_TOKEN"]
        self.env["METRONOME_PARAM_SOAK"] = "3h"
        self.assertEqual(self.poll(Instance(), 0), "running")
        newer = Instance(commit="8888888fffffffffffffffffffffffffffffffff", contained="error")
        self.soak_through(newer, 5 * MINUTE, 120 * MINUTE)
        self.assertEqual(self.poll(newer, 120 * MINUTE), "succeeded")
        report = self.report()
        self.assertEqual(report["outcome"], "failed")
        self.assertIn("could not be judged for 2h", report["reason"])
        self.assertIn("no GitHub token", report["reason"])

    def test_a_cancelled_run_clears_the_state_so_a_later_claim_starts_afresh(self):
        instance = Instance(contained="diverged")
        self.poll(instance, 0)
        self.assertTrue(os.path.exists(self.env["METRONOME_SOAK_STATE"]))
        self.assertTrue(self.poll(instance, 121 * MINUTE).startswith("cancelled"))
        self.assertFalse(os.path.exists(self.env["METRONOME_SOAK_STATE"]))
        self.assertEqual(self.poll(instance, 122 * MINUTE), "running")

    def test_a_404_for_a_private_repository_without_a_token_names_the_missing_token(self):
        del self.env["GH_TOKEN"]
        private = RepoInstance(contained="missing", repo_status=404)
        self.assertEqual(self.poll(private, 0), "running")
        line = self.poll(private, 121 * MINUTE)
        self.assertIn("could not tell", line)
        self.assertIn("no GitHub token", line)
        self.assertNotIn("does not contain", line)
        self.assertEqual(sum(f"/repos/{REPO}" == url[len("https://api.github.com"):] for url in private.asked), 2)

    def test_a_404_for_a_public_repository_without_a_token_is_not_deployed(self):
        del self.env["GH_TOKEN"]
        public = RepoInstance(contained="missing", repo_status=200)
        self.poll(public, 0)
        line = self.poll(public, 121 * MINUTE)
        self.assertIn("does not contain", line)
        self.assertNotIn("no GitHub token", line)

    def test_state_defaults_to_the_run_directory_keyed_by_item(self):
        del self.env["METRONOME_SOAK_STATE"]
        cwd = tempfile.TemporaryDirectory()
        self.addCleanup(cwd.cleanup)
        previous = os.getcwd()
        os.chdir(cwd.name)
        self.addCleanup(os.chdir, previous)
        for item in ("I7", "I8"):
            self.env["METRONOME_ITEM_ID"] = item
            self.poll(Instance(), 0)
        self.assertEqual(sorted(name for name in os.listdir(self.dir.name) if name.startswith("release-soak")),
                         ["release-soak-I7.json", "release-soak-I8.json"])
        self.assertEqual(os.listdir(cwd.name), [])
        self.soak_through(Instance(), 5 * MINUTE, 30 * MINUTE)
        self.assertEqual(self.poll(Instance(), 30 * MINUTE), "succeeded")
        self.assertFalse(os.path.exists(os.path.join(self.dir.name, "release-soak-I8.json")))
        self.assertTrue(os.path.exists(os.path.join(self.dir.name, "release-soak-I7.json")))

    def compares(self, instance):
        return sum("/compare/" in url for url in instance.asked)

    def test_without_a_token_a_compare_is_asked_once_per_cache_interval(self):
        del self.env["GH_TOKEN"]
        instance = Instance(contained="diverged")
        self.assertEqual(self.poll(instance, 0), "running")
        self.assertEqual(self.poll(instance, 1 * MINUTE), "running")
        self.assertEqual(self.poll(instance, 9 * MINUTE), "running")
        self.assertEqual(self.compares(instance), 1)
        self.assertEqual(self.poll(instance, 10 * MINUTE), "running")
        self.assertEqual(self.compares(instance), 2)

    def test_a_cached_compare_answer_still_starts_the_soak(self):
        del self.env["GH_TOKEN"]
        public = RepoInstance(contained="ahead")
        self.soak_through(public, 0, 30 * MINUTE)
        self.assertEqual(self.poll(public, 30 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "released")
        self.assertEqual(self.compares(public), 1)

    def test_the_cache_keeps_only_the_running_image(self):
        del self.env["GH_TOKEN"]
        self.poll(Instance(contained="diverged"), 0)
        newer = Instance(commit="8888888fffffffffffffffffffffffffffffffff", contained="diverged")
        self.poll(newer, 1 * MINUTE)
        self.assertEqual(self.compares(newer), 1)
        self.assertEqual(list(self.state()["compare"]), [f"{MERGE}...8888888fffffffffffffffffffffffffffffffff"])

    def test_without_a_token_an_unreadable_compare_is_asked_again_next_poll(self):
        del self.env["GH_TOKEN"]
        instance = Instance(contained="error")
        self.assertEqual(self.poll(instance, 0), "running")
        self.assertEqual(self.poll(instance, 1 * MINUTE), "running")
        self.assertEqual(self.compares(instance), 2)
        self.assertEqual(self.state()["compare"], {})
        instance.contained = "diverged"
        self.poll(instance, 2 * MINUTE)
        self.poll(instance, 3 * MINUTE)
        self.assertEqual(self.compares(instance), 3)

    def test_with_a_token_every_poll_compares(self):
        instance = Instance(contained="diverged")
        self.poll(instance, 0)
        self.poll(instance, 1 * MINUTE)
        self.assertEqual(self.compares(instance), 2)

    def test_a_rate_limited_compare_keeps_the_run_running_and_is_asked_again(self):
        for code, headers in ((403, {"x-ratelimit-remaining": "0", "x-ratelimit-reset": "1765600000"}),
                              (429, {"retry-after": "60"})):
            with self.subTest(code=code):
                self.setUp()
                del self.env["GH_TOKEN"]
                limited = RateLimited(code, headers, contained="missing")
                self.assertEqual(self.poll(limited, 0), "running")
                self.assertEqual(self.poll(limited, 1 * MINUTE), "running")
                self.assertEqual(self.compares(limited), 2)
                self.assertFalse(any(url.endswith(f"/repos/{REPO}") for url in limited.asked))
                self.assertIsNone(self.report())
                line = self.poll(limited, 121 * MINUTE)
                self.assertIn("could not tell", line)
                self.assertNotIn("does not contain", line)

    def test_a_rate_limited_compare_during_the_soak_does_not_fail_it(self):
        self.poll(Instance(), 0)
        limited = RateLimited(429, {"retry-after": "60"}, commit="8888888fffffffffffffffffffffffffffffffff",
                              contained="behind")
        self.assertEqual(self.poll(limited, 5 * MINUTE), "running")
        self.assertIsNone(self.report())

    def test_a_rate_limited_repository_probe_is_not_read_as_private(self):
        del self.env["GH_TOKEN"]
        limited = RepoInstance(contained="missing", repo_status=403)
        limited.repo_headers = {"x-ratelimit-remaining": "0"}
        self.poll(limited, 0)
        self.assertEqual(self.state()["compare"], {})

    def test_a_gap_that_restarted_the_soak_does_not_become_the_cadence(self):
        for now in range(0, 24 * MINUTE, 6 * MINUTE):
            self.poll(Instance(), now)
        # 13m after a 6m cadence restarts the soak at 31m; another 13m is still over twice the 6m cadence.
        self.assertEqual(self.poll(Instance(), 31 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(), 44 * MINUTE), "running")
        state = self.state()
        self.assertEqual((state["soak_started"], state["poll_interval"]), (44 * MINUTE, 6 * MINUTE))

    def test_with_no_cadence_known_a_gap_that_restarted_the_soak_does_not_become_the_cadence(self):
        self.poll(Instance(), 0)
        # 40m after the soak started restarts it; a 70m outage next is not measured against twice that 40m.
        self.assertEqual(self.poll(Instance(), 40 * MINUTE), "running")
        self.assertNotIn("poll_interval", self.state())
        self.assertEqual(self.poll(Instance(), 110 * MINUTE), "running")
        self.assertIsNone(self.report())
        # A 3m cadence then shows, so 7m, just over twice it, restarts the soak again.
        self.poll(Instance(), 113 * MINUTE)
        self.poll(Instance(), 116 * MINUTE)
        self.assertEqual(self.poll(Instance(), 123 * MINUTE), "running")
        state = self.state()
        self.assertEqual((state["soak_started"], state["poll_interval"]), (123 * MINUTE, 3 * MINUTE))

    def test_growing_tolerated_gaps_do_not_widen_the_restart_bound(self):
        for now in range(0, 6 * MINUTE, MINUTE):
            self.assertEqual(self.poll(Instance(), now), "running", now)
        # 5m is within GRACE; 10m and then 20m are each more than twice the 1m cadence, so each restarts the soak.
        self.assertEqual(self.poll(Instance(), 10 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(), 20 * MINUTE), "running")
        self.assertEqual(self.state()["soak_started"], 20 * MINUTE)
        self.assertEqual(self.poll(Instance(), 40 * MINUTE), "running")
        self.assertIsNone(self.report())
        state = self.state()
        self.assertEqual((state["soak_started"], state["poll_interval"]), (40 * MINUTE, MINUTE))

    def test_one_gap_before_the_soak_does_not_become_the_cadence(self):
        self.assertEqual(self.poll(Instance(contained="behind"), 0), "running")
        self.assertEqual(self.poll(Instance(), 60 * MINUTE), "running")
        self.assertNotIn("poll_interval", self.state())
        # 100m unobserved after one 60m wait for the deploy still restarts the soak rather than signing off.
        self.assertEqual(self.poll(Instance(), 160 * MINUTE), "running")
        self.assertEqual(self.state()["soak_started"], 160 * MINUTE)
        self.assertIsNone(self.report())

    def test_a_single_bad_probe_on_a_10m_cadence_only_waits(self):
        for bad in (Instance(ready=503), Instance(health=0)):
            with self.subTest(probe=(bad.health, bad.ready)):
                self.setUp()
                self.poll(Instance(contained="behind"), 0)
                self.poll(Instance(), 10 * MINUTE)
                self.poll(Instance(), 20 * MINUTE)
                self.assertEqual(self.poll(bad, 30 * MINUTE), "running")
                self.assertIsNone(self.report())
                self.assertEqual(self.poll(Instance(), 40 * MINUTE), "succeeded")
                self.assertEqual(self.report()["outcome"], "released")

    def test_two_bad_probes_in_a_row_on_a_10m_cadence_fail_the_soak(self):
        self.poll(Instance(contained="behind"), 0)
        self.poll(Instance(), 10 * MINUTE)
        self.assertEqual(self.poll(Instance(ready=503), 20 * MINUTE), "running")
        self.assertEqual(self.poll(Instance(ready=503), 30 * MINUTE), "succeeded")
        self.assertEqual(self.report()["outcome"], "failed")
        self.assertIn("soak failed 20 minutes in", self.report()["reason"])

    def test_a_rollback_on_a_10m_cadence_still_fails_at_once(self):
        self.poll(Instance(contained="behind"), 0)
        self.poll(Instance(), 10 * MINUTE)
        self.assertEqual(self.poll(Instance(commit="7777777ddddddddddddddddddddddddddddddddd", contained="behind"),
                                   20 * MINUTE), "succeeded")
        self.assertIn("no longer contains", self.report()["reason"])

    def test_state_path_without_an_item(self):
        self.assertEqual(release_soak.state_path("/run/R9/release.json", ""), "/run/R9/release-soak.json")
        self.assertEqual(release_soak.state_path("/run/R9/release.json", "a/b"), "/run/R9/release-soak-a_b.json")


class RepoInstance(Instance):
    def __init__(self, repo_status=200, **kwargs):
        super().__init__(**kwargs)
        self.repo_status, self.repo_headers = repo_status, {}

    def __call__(self, url, headers=None):
        if url.endswith(f"/repos/{REPO}"):
            self.asked.append(url)
            return (self.repo_status, ({"full_name": REPO} if self.repo_status == 200 else {"message": "Not Found"}),
                    self.repo_headers)
        return super().__call__(url, headers)


class RateLimited(Instance):
    """GitHub with its rate limit spent: every compare answers `code` with `headers`."""

    def __init__(self, code, headers, **kwargs):
        super().__init__(**kwargs)
        self.code, self.headers = code, headers

    def __call__(self, url, headers=None):
        if "/compare/" in url:
            self.asked.append(url)
            return self.code, {"message": "API rate limit exceeded"}, self.headers
        return super().__call__(url, headers)


class GetJsonTest(unittest.TestCase):
    def setUp(self):
        self.addCleanup(setattr, release_soak, "poll_deadline", release_soak.poll_deadline)
        release_soak.poll_deadline = None

    def http_error(self, code, headers, read):
        message = release_soak.http.client.HTTPMessage()
        for name, value in headers.items():
            message[name] = value
        error = release_soak.urllib.error.HTTPError(BASE, code, "error", message, None)
        error.read = read
        return error

    def get(self, error):
        with mock.patch.object(release_soak.urllib.request, "urlopen", side_effect=error):
            return release_soak.get_json(BASE + "/x")

    def test_an_error_body_is_parsed_with_its_headers(self):
        error = self.http_error(404, {"X-RateLimit-Remaining": "59"}, lambda: b'{"message": "Not Found"}')
        self.assertEqual(self.get(error), (404, {"message": "Not Found"}, {"x-ratelimit-remaining": "59"}))

    def test_a_failed_error_body_read_is_no_response(self):
        for failure in (TimeoutError(), release_soak.http.client.IncompleteRead(b""), ConnectionResetError(),
                        release_soak.urllib.error.URLError("reset")):
            with self.subTest(failure=type(failure).__name__):
                error = self.http_error(500, {}, mock.Mock(side_effect=failure))
                self.assertEqual(self.get(error), (0, None, {}))

    def test_a_rate_limit_is_kept_when_its_body_cannot_be_read(self):
        error = self.http_error(403, {"X-RateLimit-Remaining": "0"}, mock.Mock(side_effect=TimeoutError()))
        status, body, headers = self.get(error)
        self.assertEqual((status, body), (403, None))
        self.assertTrue(release_soak.rate_limited(status, headers))

    def test_rate_limited_needs_the_headers(self):
        self.assertTrue(release_soak.rate_limited(429, {"retry-after": "30"}))
        self.assertTrue(release_soak.rate_limited(403, {"x-ratelimit-remaining": "0"}))
        self.assertFalse(release_soak.rate_limited(403, {"x-ratelimit-remaining": "12"}))
        self.assertFalse(release_soak.rate_limited(403, {}))
        self.assertFalse(release_soak.rate_limited(404, {"retry-after": "30"}))


class DeadlineTest(unittest.TestCase):
    def setUp(self):
        self.addCleanup(setattr, release_soak, "poll_deadline", release_soak.poll_deadline)

    def test_a_spent_poll_budget_makes_no_request(self):
        release_soak.poll_deadline = release_soak.time.monotonic() - 1
        with mock.patch.object(release_soak.urllib.request, "urlopen", side_effect=AssertionError("called")):
            self.assertEqual(release_soak.get_json(BASE + "/healthz"), (0, None, {}))

    def test_each_request_gets_only_what_is_left_of_the_poll_budget(self):
        release_soak.poll_deadline = release_soak.time.monotonic() + 5
        timeouts = []

        def urlopen(request, timeout):
            timeouts.append(timeout)
            raise release_soak.urllib.error.URLError("slow")

        with mock.patch.object(release_soak.urllib.request, "urlopen", side_effect=urlopen):
            self.assertEqual(release_soak.get_json(BASE + "/healthz"), (0, None, {}))
        self.assertLessEqual(timeouts[0], 5)
        self.assertGreater(timeouts[0], 0)

    def test_a_poll_sets_a_whole_poll_deadline(self):
        seen = []

        def instance(url, headers=None):
            seen.append(release_soak.poll_deadline - release_soak.time.monotonic())
            return Instance()(url, headers)

        chosen = release_soak.settings({"METRONOME_PUBLIC_URL": BASE})
        with mock.patch.object(release_soak, "get_json", instance):
            release_soak.evaluate(brief(), chosen, {"GH_TOKEN": "t"}, {}, 0)
        self.assertTrue(seen and all(0 < left <= release_soak.DEADLINE for left in seen))


class SubmitTest(unittest.TestCase):
    def test_prints_the_task_and_the_status_command(self):
        out = io.StringIO()
        env = {"METRONOME_STAGE": "release", "METRONOME_ITEM_ID": "I7", "METRONOME_PUBLIC_URL": BASE}
        with redirect_stdout(out):
            release_soak.submit(env)
        task = parse_json(out.getvalue(), "submit output")
        self.assertEqual(task["task"], "release-soak:I7")
        self.assertTrue(task["resumable"])
        self.assertEqual(task["status"][-1], "--status")
        self.assertEqual(task["status"][-2], os.path.abspath(release_soak.__file__))

    def test_refuses_any_other_stage(self):
        with self.assertRaises(SystemExit):
            release_soak.submit({"METRONOME_STAGE": "execute", "METRONOME_PUBLIC_URL": BASE})


if __name__ == "__main__":
    unittest.main()
