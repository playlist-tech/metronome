#!/usr/bin/env python3
"""Release runner for a workstream whose merged work ships by a Metronome pin bump.

Registered as the `metronome-release` command and run as a remote release dispatcher. It signs an item off
(`released`) once, for every merged PR of the item, the image the instance runs contains the PR's merge commit and
/healthz and /readyz have stayed green for the soak window. Metronome records the report; this command never signs
off or finishes a release itself.

The submit step prints the task reference. The status step runs every poll and prints `running`, `succeeded` (the
report is in METRONOME_RELEASE_FILE) or `cancelled REASON` (the run drops and the item stays in Release).
"""
import http.client
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

GITHUB_API = "https://api.github.com"
DURATION = r"[1-9][0-9]{0,2}m|[1-9]h"
REPO = r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+"
SHA = re.compile(r"[0-9a-fA-F]{7,40}")
REPORT_TEXT_BYTES = 500
STATE_FILE = "release-soak.json"
# Seconds for every HTTP call of one poll together, under the 60s after which Metronome kills a status command
# (the bound adapters/corvus/earlier_tries.py cites from internal/cli/run_remote.go at a1be8cb).
DEADLINE = 40
HTTP_TIMEOUT = 20
# A soak fails only at its second bad poll in a row and once the instance has not been seen green for this long, so
# one timed-out or 5xx probe, such as a 503 while a newer pin bump rolls out, does not end it at any cadence.
GRACE = 5 * 60
# Without a token GitHub allows 60 requests an hour per address, so each (merge commit, image commit) compare answer
# is reused for this long instead of being asked again every poll.
COMPARE_CACHE_TTL = 10 * 60
poll_deadline = None

SETTINGS = {
    "soak": ("30m", DURATION),
    "deploy_wait": ("2h", DURATION),
    "opt_out_label": ("manual-release", r"[a-z0-9][a-z0-9:_. -]{0,39}"),
    "commit_repo": ("playlist-tech/metronome", REPO),
    "healthz_url": ("", r"https?://[A-Za-z0-9._:-]+(/[A-Za-z0-9._~/-]*)?"),
}


class SettingsError(ValueError):
    pass


def minutes(value):
    return int(value[:-1]) * (60 if value.endswith("h") else 1)


def settings(env):
    chosen = {}
    for name, (default, pattern) in SETTINGS.items():
        value = env.get("METRONOME_PARAM_" + name.upper(), "") or default
        if value and not re.fullmatch(pattern, value):
            raise SettingsError(f"the {name} param {value!r} does not match {pattern}")
        chosen[name] = value
    base = chosen["healthz_url"] or env.get("METRONOME_PUBLIC_URL", "")
    if not base:
        raise SettingsError("set the healthz_url param, or METRONOME_PUBLIC_URL, to the instance's address")
    chosen["base"] = base.rstrip("/")
    return chosen


def one_line(text, limit=REPORT_TEXT_BYTES):
    flat = " ".join(str(text or "").split())
    encoded = flat.encode()
    if len(encoded) <= limit:
        return flat
    return encoded[:limit - 3].decode(errors="ignore").rstrip() + "..."


def github_token(repo, env):
    # The names a dispatch github_token is delivered under (docs/runners.md, "Dispatch GitHub tokens"), then ambient.
    owner = re.sub(r"[^A-Z0-9]", "_", repo.split("/")[0].upper())
    for name in ("METRONOME_GITHUB_TOKEN", "METRONOME_GITHUB_TOKEN_" + owner, "GH_TOKEN", "GITHUB_TOKEN"):
        if env.get(name, "").strip():
            return env[name].strip()
    return ""


TRANSIENT = (urllib.error.URLError, TimeoutError, http.client.HTTPException, OSError)


def lowered(headers):
    return {str(name).lower(): str(value) for name, value in (headers or {}).items()}


def rate_limited(status, headers):
    """GitHub's answer when a rate limit is spent: 403 or 429 with x-ratelimit-remaining 0 or a retry-after."""
    return status in (403, 429) and (headers.get("x-ratelimit-remaining") == "0" or "retry-after" in headers)


def get_json(url, headers=None):
    """(HTTP status, parsed JSON body or None, response headers lowercased). A connection failure is status 0."""
    left = HTTP_TIMEOUT if poll_deadline is None else min(HTTP_TIMEOUT, poll_deadline - time.monotonic())
    if left <= 0:
        return 0, None, {}
    request = urllib.request.Request(url, headers=headers or {})
    try:
        with urllib.request.urlopen(request, timeout=left) as response:
            status, answer = response.status, lowered(response.headers)
            raw = response.read()
    except urllib.error.HTTPError as error:
        status, answer = error.code, lowered(error.headers)
        try:
            raw = error.read()
        except TRANSIENT:
            # The status line arrived but the body did not: only a rate limit is still recognisable without it.
            return (status, None, answer) if rate_limited(status, answer) else (0, None, {})
    except TRANSIENT:
        return 0, None, {}
    try:
        body = json.loads(raw)
    except ValueError:
        body = None
    return status, body if isinstance(body, dict) else None, answer


def probe(base):
    """The instance's state: (deployed commit, problem). The problem is empty when /healthz and /readyz are green."""
    status, body, _ = get_json(base + "/healthz")
    if status != 200 or not body or body.get("status") != "ok":
        return "", f"/healthz answered {'no response' if not status else 'HTTP %d' % status}" + (
            f" with status {body.get('status')!r}" if body and body.get("status") not in (None, "ok") else "")
    commit = str(body.get("commit") or "").strip()
    status, ready, _ = get_json(base + "/readyz")
    if status != 200:
        state = f" ({ready.get('status')})" if ready and ready.get("status") else ""
        return commit, f"/readyz answered {'no response' if not status else 'HTTP %d' % status}{state}"
    return commit, ""


def contains(repo, merge_commit, deployed, env, public=None, cache=None, now=0):
    """True when `deployed` is `merge_commit` or descends from it, False when it does not, None when unreadable.

    `public` caches, per poll, whether the repository can be read without a token. Without a token, `cache` keeps
    each pair's definite answer, with the time it was read, for COMPARE_CACHE_TTL; an unreadable one, a rate limit
    included, is never kept, so the next poll asks again.
    """
    if not SHA.fullmatch(merge_commit) or not SHA.fullmatch(deployed):
        return None
    short = min(len(merge_commit), len(deployed))
    if merge_commit[:short].lower() == deployed[:short].lower():
        return True
    base = (env.get("METRONOME_GITHUB_API_URL", "") or GITHUB_API).rstrip("/")
    url = f"{base}/repos/{repo}/compare/{merge_commit}...{deployed}"
    headers = {"Accept": "application/vnd.github+json"}
    token = github_token(repo, env)
    if token:
        headers["Authorization"] = "Bearer " + token
    key = f"{merge_commit}...{deployed}"
    if not token and cache is not None and key in cache:
        return cache[key][0]
    answer = compare(repo, base, url, headers, token, public)
    if answer is not None and not token and cache is not None:
        cache[key] = [answer, now]
    return answer


def compare(repo, base, url, headers, token, public):
    status, body, answer = get_json(url, headers)
    if rate_limited(status, answer):
        return None
    if status == 404:
        # GitHub also answers 404, not 403, for a private repository read without a token, so without one the 404
        # only means "not deployed" when the repository itself is readable.
        if not token:
            if public is None:
                public = {}
            if repo not in public:
                status, _, answer = get_json(f"{base}/repos/{repo}", headers)
                if rate_limited(status, answer):
                    return None
                public[repo] = status == 200
            if not public[repo]:
                return None
        # GitHub does not know one of the commits in this repository, so the image was not built from it.
        return False
    if status != 200 or not body:
        return None
    # "ahead" and "identical" mean the deployed commit has the merge commit in its history; "behind" and
    # "diverged" mean it does not.
    return body.get("status") in ("ahead", "identical")


def opted_out(item, label):
    labels = item.get("labels") if isinstance(item, dict) else None
    return any(isinstance(value, str) and value.strip().lower() == label.lower() for value in labels or [])


def failed(reason, state):
    return "succeeded", {"outcome": "failed", "reason": one_line(reason)}, state


def evaluate(brief, chosen, env, state, now):
    """One poll. Returns (line, report, state): `running`, `succeeded` with a report, or `cancelled REASON`."""
    item = brief.get("item") if isinstance(brief.get("item"), dict) else {}
    prs = [pr for pr in brief.get("prs") or [] if isinstance(pr, dict)]
    state = dict(state or {})
    state.setdefault("first_polled", now)
    label = chosen["opt_out_label"]
    if opted_out(item, label):
        return failed(f"Left for a person: the item has the {label!r} label, so it is not signed off automatically. "
                      "Check it and finish the release by hand.", state)
    if not prs:
        return failed("The release brief lists no merged pull requests, so there is nothing to check against the "
                      "deployed image.", state)
    for pr in prs:
        where = f"{pr.get('repo', '')}#{pr.get('number', '')}"
        if str(pr.get("repo", "")).lower() != chosen["commit_repo"].lower():
            return failed(f"{where} is not in {chosen['commit_repo']}, the repository whose commit /healthz reports, "
                          "so its deploy cannot be checked here. Check it and finish the release by hand.", state)
        if not SHA.fullmatch(str(pr.get("merge_commit") or "")):
            return failed(f"{where} has no usable merge commit recorded, so it cannot be matched to the deployed "
                          "image. Check it and finish the release by hand.", state)
    global poll_deadline
    poll_deadline = time.monotonic() + DEADLINE
    deployed, problem = probe(chosen["base"])
    soaking = "soak_started" in state
    gap = now - state.get("last_polled", state.get("soak_started", now))
    # A gap over GRACE and over twice the dispatcher's cadence means the instance went unobserved past that cadence,
    # so the window so far was not seen green throughout and the soak starts again. The cadence is the first gap seen
    # twice in a row (within a quarter) and is never changed afterwards, so a run of growing but tolerated outages
    # cannot widen the bound for the next one. Until it is known the bound is GRACE, except for a gap repeating the
    # previous one, which is the cadence showing itself and so does not restart. A cadence can be as long as the
    # soak itself (a 10m poll over a 15m soak is a steady cadence, however much longer than half the soak), because
    # every soak window then still holds a poll. A gap longer than the soak cannot be a cadence: two such gaps in a
    # row are two outages, not a cadence, and each restarts the soak.
    previous = state.get("last_gap") if "last_polled" in state else None
    longest_cadence = minutes(chosen["soak"]) * 60
    repeated = bool(previous) and abs(gap - previous) <= previous / 4 and gap <= longest_cadence
    cadence = state.get("poll_interval")
    restarted = soaking and gap > max(GRACE, 2 * (cadence or 0)) and not (cadence is None and repeated)
    if restarted:
        state.update(soak_started=now, checks=0)
    elif repeated and cadence is None:
        state["poll_interval"] = gap
    if "last_polled" in state:
        state["last_gap"] = gap
    state["last_polled"] = now
    if problem:
        if soaking:
            # One bad poll only waits, whatever the cadence; a second in a row fails once GRACE has passed unseen green.
            state["bad_polls"] = state.get("bad_polls", 0) + 1
            unseen = now - max(state.get("last_green", state["soak_started"]), state["soak_started"])
            if state["bad_polls"] < 2 or unseen < GRACE:
                return "running", None, state
            return failed(f"The soak failed {int((now - state['soak_started']) // 60)} minutes in: {problem}.", state)
        return wait(state, chosen, now, f"the instance is not healthy yet ({problem})")
    state.pop("bad_polls", None)
    if soaking:
        state["last_green"] = now
    if not deployed:
        return wait(state, chosen, now, "/healthz reports no commit, so the running image is unknown")
    if soaking and deployed == state.get("commit"):
        state["checks"] = state.get("checks", 0) + 1
        state["confirmed"] = now
        return finish(prs, chosen, deployed, state, now)
    missing, unreadable, public = [], [], {}
    # Only fresh answers for the running image are kept, so the cache never outgrows the item's PRs.
    kept = state.get("compare") if isinstance(state.get("compare"), dict) else {}
    cache = {key: entry for key, entry in kept.items()
             if key.endswith("..." + deployed) and isinstance(entry, list) and len(entry) == 2
             and isinstance(entry[1], (int, float)) and 0 <= now - entry[1] < COMPARE_CACHE_TTL}
    for pr in prs:
        found = contains(chosen["commit_repo"], str(pr["merge_commit"]), deployed, env, public, cache, now)
        where = f"{pr.get('repo', '')}#{pr.get('number', '')} ({str(pr['merge_commit'])[:12]})"
        if found is False:
            missing.append(where)
        elif found is None:
            unreadable.append(where)
    state["compare"] = cache
    if soaking and missing:
        return failed(f"The running image {deployed[:12]} no longer contains {', '.join(missing)}; the deploy "
                      "was rolled back or replaced.", state)
    if missing or unreadable:
        text = []
        if missing:
            text.append(f"image {deployed[:12]} does not contain {', '.join(missing)}")
        if unreadable:
            text.append(f"could not tell whether image {deployed[:12]} contains {', '.join(unreadable)}"
                        + ("" if github_token(chosen["commit_repo"], env) else " (no GitHub token is available)"))
        return wait(state, chosen, now, "; ".join(text))
    # Every merge commit is in the running image: the soak starts at the first poll that sees it, and a newer
    # rollout that still contains them starts it again. A polling gap beyond the cadence also starts it again (above).
    state.update(commit=deployed, soak_started=now, last_green=now, confirmed=now, checks=1)
    return finish(prs, chosen, deployed, state, now)


def wait(state, chosen, now, why):
    # Before the soak, deploy_wait bounds the wait for the deploy. Once soaking, it bounds how long polls may go
    # without confirming the image, and then the owner is asked rather than the run dropped.
    limit = minutes(chosen["deploy_wait"]) * 60
    if "soak_started" in state:
        if now - state.get("confirmed", state["soak_started"]) >= limit:
            return failed(f"The soak could not be judged for {chosen['deploy_wait']}: {why}.", state)
        return "running", None, state
    if now - state["first_polled"] >= limit:
        return f"cancelled not deployed within {chosen['deploy_wait']}: {one_line(why, 250)}", None, state
    return "running", None, state


def finish(prs, chosen, deployed, state, now):
    elapsed = now - state["soak_started"]
    if elapsed < minutes(chosen["soak"]) * 60:
        return "running", None, state
    merged = ", ".join(f"{pr['repo']}#{pr['number']}" for pr in prs)
    summary = (f"Image {deployed[:12]} contains the merge commit of {merged}; /healthz and /readyz stayed green for "
               f"{chosen['soak']} ({state.get('checks', 1)} checks).")
    return "succeeded", {"outcome": "released", "summary": one_line(summary),
                         "evidence": chosen["base"] + "/healthz"}, state


def read_brief(path):
    try:
        with open(path) as handle:
            brief = json.load(handle)
    except OSError as error:
        sys.exit(f"release_soak: cannot read the brief: {error.strerror or type(error).__name__}")
    except ValueError:
        sys.exit("release_soak: the brief is not valid JSON")
    if not isinstance(brief, dict):
        sys.exit("release_soak: the brief is not a JSON object")
    return brief


def read_state(path):
    try:
        with open(path) as handle:
            state = json.load(handle)
    except (OSError, ValueError):
        return {}
    return state if isinstance(state, dict) else {}


def write_json(path, value):
    with open(path, "w") as handle:
        json.dump(value, handle)


def submit(env=os.environ):
    if env.get("METRONOME_STAGE") != "release":
        sys.exit("release_soak: this command only handles the release stage; set the dispatcher's stage to release")
    try:
        settings(env)
    except SettingsError as error:
        sys.exit(f"release_soak: {error}")
    item = env.get("METRONOME_ITEM_ID", "") or "item"
    status = [sys.executable, os.path.abspath(__file__), "--status"]
    print(json.dumps({"task": f"release-soak:{item}", "status": status, "resumable": True}))


def state_path(release_file, item):
    """The soak state next to the run's report file, one file per item."""
    key = re.sub(r"[^A-Za-z0-9_.-]", "_", item)
    name = f"release-soak-{key}.json" if key else STATE_FILE
    return os.path.join(os.path.dirname(os.path.abspath(release_file)), name)


def status(env=os.environ, now=None):
    release_file = env.get("METRONOME_RELEASE_FILE", "")
    if not release_file:
        sys.exit("release_soak: METRONOME_RELEASE_FILE is required")
    try:
        chosen = settings(env)
    except SettingsError as error:
        sys.exit(f"release_soak: {error}")
    brief = read_brief(env.get("METRONOME_BRIEF", ""))
    path = env.get("METRONOME_SOAK_STATE", "") or state_path(release_file, env.get("METRONOME_ITEM_ID", ""))
    line, report, state = evaluate(brief, chosen, env, read_state(path), time.time() if now is None else now)
    if report is not None:
        write_json(release_file, report)
    if report is not None or line.startswith("cancelled"):
        # A recorded report or a dropped run ends this check; a later claim of the item soaks afresh.
        if os.path.exists(path):
            os.remove(path)
    elif state is not None:
        write_json(path, state)
    print(line)


if __name__ == "__main__":
    status() if sys.argv[1:2] == ["--status"] else submit()
