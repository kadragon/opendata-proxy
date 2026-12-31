"""Run from ~/services/opendata-proxy as the owner of the production checkout."""

import fcntl
import json
import os
import subprocess
import sys
import tempfile
import time
from pathlib import Path

REPO = "repos/kadragon/opendata-proxy"
PENDING = Path(".deploy-pending")
ALERTED = Path(".deploy-alerted")
ERROR = "deployment error: inspect checkout, CI, containers and .deploy-pending"


def run(*args, timeout=90):
    # Git, Compose and HTTP diagnostics can contain credentials. Log only our stages.
    return subprocess.run(args, check=True, timeout=timeout, stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                          text=True).stdout.strip()


def git(*args):
    return run("git", "-C", "src", *args)


def api(path):
    return json.loads(run("gh", "api", f"{REPO}/{path}"))


def green(page, key):
    rows = page[key]
    # Fail closed on incomplete pages and on any non-successful conclusion.
    return len(rows) == page["total_count"] and all(
        row["status"] == "completed" and row["conclusion"] == "success"
        for row in rows
    )


def ci_passed(sha):
    runs = api(f"actions/runs?head_sha={sha}&per_page=100")
    if not green(runs, "workflow_runs") or not any(
        row["path"] == ".github/workflows/ci.yml" and row["event"] == "push"
        and row["head_branch"] == "main" and row["head_sha"] == sha
        for row in runs["workflow_runs"]
    ):
        return False
    # The combined status is "pending" even on success when there are no legacy statuses.
    status = api(f"commits/{sha}/status")
    if status["total_count"] != 0 and status["state"] != "success":
        return False
    checks = api(f"commits/{sha}/check-runs?per_page=100")
    return green(checks, "check_runs") and any(
        row["name"] == "ci" and row["app"]["slug"] == "github-actions"
        and row["head_sha"] == sha for row in checks["check_runs"]
    )


def healthy(url):
    response = run("curl", "-qfsS", "--max-time", "5", "-w", "\\n%{http_code}", url)
    body, code = response.rsplit("\n", 1)
    return code == "200" and json.loads(body) == {"status": "ok"}


def rebuild():
    run("docker", "compose", "up", "-d", "--build", timeout=900)
    for attempt in range(6):
        if attempt:
            time.sleep(5)
        try:
            ip = run("docker", "inspect", "-f",
                     '{{(index .NetworkSettings.Networks "opendata-proxy_default").IPAddress}}',
                     "opendata-proxy")
            if (ip and healthy(f"http://{ip}:8080/health")
                    and healthy("https://opendata-proxy.kadragon.work/health")):
                print("local and public health OK")
                return
        except (subprocess.SubprocessError, ValueError):
            pass
    raise RuntimeError("health checks failed")


def deploy():
    if PENDING.exists():
        sys.exit("interrupted deployment: inspect .deploy-pending before recovery")
    if git("branch", "--show-current") != "main" or git("status", "--porcelain"):
        sys.exit("manual intervention: checkout must be clean and on main")
    previous = git("rev-parse", "HEAD")
    git("fetch", "origin", "refs/heads/main:refs/remotes/origin/main")
    target = git("rev-parse", "origin/main")
    if target == previous:
        print("no change", previous)
        return
    print("checking", previous, "->", target)
    git("merge-base", "--is-ancestor", previous, target)
    if (git("diff", "--name-only", previous, target, "--", "docker-compose.yaml")
            or Path("docker-compose.yaml").read_bytes() != Path("src/docker-compose.yaml").read_bytes()):
        sys.exit(f"manual Compose review required for {target}")
    if not ci_passed(target):
        print("CI missing, pending or unsuccessful: skipping")
        return

    PENDING.write_text(previous + "\n")
    print("deploying", target)
    # Pull the checked object locally. A second network fetch could pick up a newer push.
    git("pull", "--ff-only", ".", target)
    if git("rev-parse", "HEAD") != target:
        sys.exit("unexpected HEAD after pull: inspect .deploy-pending")
    try:
        rebuild()
    except (OSError, RuntimeError, subprocess.SubprocessError, ValueError):
        print("deployment failed, rolling back to", previous)
        git("switch", "--detach", previous)
        rebuild()
        PENDING.unlink()
        sys.exit("rollback complete: checkout detached, automatic deployment paused")
    PENDING.unlink()
    print("deployed", target)


def save_alerts(entries):
    """Replace the state under .deploy.lock without truncating the previous record."""
    if not entries:
        ALERTED.unlink(missing_ok=True)
        return
    with tempfile.NamedTemporaryFile(dir=ALERTED.parent, mode="w", delete=False) as tmp:
        path = Path(tmp.name)
        try:
            tmp.write("\n".join(sorted(entries)))
            tmp.flush()
            os.fsync(tmp.fileno())
            path.replace(ALERTED)
        finally:
            path.unlink(missing_ok=True)
    directory = os.open(ALERTED.parent, os.O_DIRECTORY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


def alert(reason):
    """Retry only known launch failures, even when deployment has recovered."""
    try:
        previous = set(ALERTED.read_text().splitlines())
    except FileNotFoundError:
        previous = set()

    first_error = f"unsent: {ERROR}"
    entries = previous - {first_error}
    if reason is None:
        entries = {line for line in entries if line.startswith(("retry: ", "unknown: "))}
    elif entries.isdisjoint({reason, f"unknown: {reason}", f"retry: {reason}"}):
        if reason == ERROR and not PENDING.exists() and first_error not in previous:
            entries.add(first_error)
        else:
            entries.add(f"retry: {reason}")

    if entries != previous:
        save_alerts(entries)
    for queued in sorted(line for line in entries if line.startswith("retry: ")):
        message = queued.removeprefix("retry: ")
        # A crash, timeout or failed final write cannot prove Hermes did not deliver.
        unknown = f"unknown: {message}"
        entries.remove(queued)
        entries.add(unknown)
        save_alerts(entries)
        try:
            run(str(Path.home() / ".local/bin/hermes"), "send", "--to", "telegram", "--quiet",
                f"opendata-proxy deployment stopped on k-server\n{message}")
        except (FileNotFoundError, PermissionError):
            entries.add(queued)
        except (OSError, subprocess.SubprocessError, UnicodeError):
            continue
        else:
            if reason is not None:
                entries.add(message)
        entries.remove(unknown)
        save_alerts(entries)

    if any(line.startswith("retry: ") for line in entries):
        print("alert command could not start: retrying on the next run")
    if any(line.startswith("unknown: ") for line in entries):
        print("alert delivery unknown: inspect .deploy-alerted before retrying")


def main():
    with open(".deploy.lock", "a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            sys.exit("deployment already in progress")
        try:
            deploy()
        except SystemExit as error:
            reason = error.code
        except Exception:
            reason = ERROR
        else:
            reason = None

        try:
            alert(reason)
        except (OSError, UnicodeError):
            print("alert state error: inspect .deploy-alerted and verify delivery manually")
        if reason is not None:
            sys.exit(reason)


if __name__ == "__main__":
    main()
