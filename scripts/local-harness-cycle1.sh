#!/usr/bin/env bash
set -euo pipefail

usage() {
    printf 'Usage: %s [--dry-run] TMX_BIN PROJECT SEAT FROZEN_SOURCE EVIDENCE_DIR\n' "${0##*/}" >&2
    printf 'Run on Fae from the cycle-1 GPU slot, against the running candidate daemon. Use a disposable seat in a scratch project.\n' >&2
    printf 'TMXG_HOME and TMX_CYCLE1_PILOT_HOME must both name the isolated pilot daemon home.\n' >&2
}

dry_run=false
if [[ ${1:-} == --dry-run ]]; then
    dry_run=true
    shift
fi
if [[ $# != 5 ]]; then
    usage
    exit 2
fi
tmx=$1 project=$2 seat=$3 source=$4 evidence=$5
endpoint=http://fae:11434/v1
model=gemma4:e4b

run() {
    if "$dry_run"; then
        printf '%q ' "$@"
        printf '\n'
    else
        "$@"
    fi
}

printf 'Cycle 1 uses %s with resident model %s.\n' "$endpoint" "$model"
if "$dry_run"; then
    run "$tmx" status
    run "$tmx" run "$seat" --project "$project" --profile free-worker --harness local --mode chat --model "fae/$model" --prompt 'Reply with READY as plain text.'
    printf 'Then verify startup, run audit, restart drill and D1, poll receipts, and run frozen verification tests on Fae.\n'
    exit 0
fi

revision=$(go version -m "$tmx" | awk -F= '/vcs.revision=/{print $2}')
if [[ -z $revision || $(git -C "$source" rev-parse HEAD) != "$revision" || -n $(git -C "$source" status --porcelain --untracked-files=no) ]]; then
    printf 'Verification source must be a clean checkout of the candidate revision.\n' >&2
    exit 1
fi
mkdir -p "$evidence"
sha256sum "$tmx" > "$evidence/binary.sha256"
read -r actual_sha _ < "$evidence/binary.sha256"
if [[ $actual_sha != "${TMX_CYCLE1_SHA256:?Set the approved frozen SHA-256}" ]]; then
    printf 'Candidate checksum mismatch.\n' >&2
    exit 1
fi
run "$tmx" status
if [[ ! -d ${TMXG_HOME:-} || ${TMXG_HOME:-} != "${TMX_CYCLE1_PILOT_HOME:?Set the isolated pilot daemon home}" ]]; then
    printf 'TMXG_HOME must point at the isolated pilot daemon home.\n' >&2
    exit 1
fi

pilot_status=0
python3 - "$tmx" "$seat" "$endpoint" "$model" "$evidence" "$project" <<'PY' || pilot_status=$?
import json
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import time
from urllib.parse import quote, urlsplit
from urllib.request import Request, urlopen

binary, name, endpoint, model, evidence, project = sys.argv[1:]
evidence = Path(evidence)
# The CLI's local auth stays in memory. Only redacted receipts are written.
owner_link = urlsplit(subprocess.check_output([binary, "open"], text=True).strip())
token = owner_link.fragment.removeprefix("token=")
base = f"{owner_link.scheme}://{owner_link.netloc}"

def request(path, body=None):
    payload = None if body is None else json.dumps(body).encode()
    req = Request(base + path, data=payload, headers={
        "Authorization": "Bearer " + token, "Content-Type": "application/json",
    })
    with urlopen(req, timeout=10) as response:
        return json.load(response)

def save(name, data):
    (evidence / name).write_text(json.dumps(data, indent=2) + "\n")

def ollama_snapshot(stage):
    snapshots = {}
    for route in ("tags", "ps"):
        with urlopen(endpoint.removesuffix("/v1") + "/api/" + route, timeout=10) as response:
            snapshots[route] = [row for row in json.load(response)["models"]
                                if model in (row.get("name"), row.get("model"))]
        save(f"{stage}-ollama-{route}.json", snapshots[route])
    if not snapshots["ps"] or not snapshots["tags"] or not snapshots["tags"][0].get("digest"):
        raise RuntimeError("resident model or digest missing from Ollama metadata")
    return snapshots["tags"][0]["digest"]

digest = ollama_snapshot("before")
subprocess.run([binary, "run", name, "--project", project, "--profile", "free-worker",
                "--harness", "local", "--mode", "chat", "--model", "fae/" + model,
                "--prompt", "Reply with READY as plain text."], check=True, timeout=30)
seat = request("/api/agents/" + quote(name, safe=""))
seat_id = seat["id"]
thread = "p-" + seat["project_id"]

def receipts():
    return json.loads(subprocess.check_output([binary, "recovery-events", seat_id], text=True))

def wait(label, match):
    deadline = time.monotonic() + 290
    while time.monotonic() < deadline:
        value = match(receipts())
        if value:
            return value
        time.sleep(0.25)
    raise RuntimeError(f"{label} timed out")

def find(rows, kind, delivery=None, turn=None):
    return next((row["envelope"] for row in rows if not row.get("rejection")
                 and row["envelope"]["kind"] == kind
                 and (delivery is None or row["envelope"].get("delivery_id") == delivery)
                 and (turn is None or row["envelope"].get("turn_id") == turn)), None)

def completed(event):
    if event["detail"].get("status") != "completed":
        raise RuntimeError(f"turn failed: {event['detail']}")

def restart_pilot_daemon():
    home = Path(os.environ["TMXG_HOME"]).resolve()
    pid = json.loads((home / "daemon.json").read_text())["pid"]
    pidfd = os.pidfd_open(pid)
    try:
        proc = Path("/proc") / str(pid)
        argv = (proc / "cmdline").read_bytes().split(b"\0")
        if not (proc / "exe").samefile(binary) or b"daemon" not in argv:
            raise RuntimeError("pilot PID does not identify the candidate daemon")
        env = (proc / "environ").read_bytes().split(b"\0")
        matches_home = os.fsencode("TMXG_HOME=" + os.environ["TMXG_HOME"]) in env
        if b"--home" in argv:
            matches_home = Path(os.fsdecode(argv[argv.index(b"--home") + 1])).resolve() == home
        if not matches_home:
            raise RuntimeError("pilot process does not use the isolated state home")
        signal.pidfd_send_signal(pidfd, signal.SIGKILL)
        if not select.select([pidfd], [], [], 10)[0]:
            raise RuntimeError("isolated pilot daemon did not exit after SIGKILL")
    finally:
        os.close(pidfd)
    subprocess.run([binary, "up"], check=True, timeout=30)
    new_pid = json.loads((home / "daemon.json").read_text())["pid"]
    save("restart-process.json", {"before_pid": pid, "after_pid": new_pid})

def audit_effects(target, delivery, marker, filename):
    messages = request("/api/messages?limit=100")
    replies = [item for item in messages if item.get("reply_to") == delivery and item["from"] == target["id"]]
    if len(replies) != 1 or filename not in replies[0]["body"]:
        return None
    entries = request("/api/board/log?thread=" + quote(thread, safe=""))["entries"]
    if sum(entry["text"] == marker and entry.get("by_id") == target["id"] for entry in entries) != 1:
        return None
    path = Path(target["cwd"]) / filename
    if not path.is_file():
        return None
    contents = path.read_text()
    return contents if all(term in contents.lower() for term in ("cpu", "ram", "tmx")) else None

def audit(job, restart=False):
    start = time.monotonic()
    filename = f"cycle1-{job}.md"
    marker = f"Cycle 1 {job} receipt: {filename}"
    prompt = (f"Use shell with command system_info. Write its CPU, RAM and tmx daemon readings to {filename} "
              f"using write_receipt. File exactly one thread_add with text {marker!r}. "
              f"Use mail_reply on the incoming ID, returning {filename}. Then give a short final answer.")
    message = request("/api/messages", {"to": seat_id, "body": prompt})
    delivery = message["id"]
    admission = wait(f"{job} acceptance", lambda rows: find(rows, "input_accepted", delivery))
    if admission["schema_version"] != 1 or admission["detail"].get("evidence") != "native":
        raise RuntimeError("invalid native acceptance envelope")
    turn = admission["turn_id"]
    if restart:
        wait(f"{job} active turn", lambda rows: find(rows, "working", delivery, turn))
        if find(receipts(), "result", delivery, turn):
            raise RuntimeError("turn completed before restart")
        restart_pilot_daemon()
    result = wait(f"{job} result", lambda rows: find(rows, "result", delivery, turn))
    completed(result)
    if result["detail"]["receipt_id"] != admission["detail"]["receipt_id"]:
        raise RuntimeError("result did not correlate with durable admission")
    if restart and result["process_generation"] == admission["process_generation"]:
        raise RuntimeError("result did not cross a process replacement")
    rows = receipts()
    for kind in ("input_accepted", "result"):
        if sum(not row.get("rejection") and row["envelope"]["kind"] == kind
               and row["envelope"].get("delivery_id") == delivery for row in rows) != 1:
            raise RuntimeError(f"expected one {kind} receipt")
    contents = audit_effects(seat, delivery, marker, filename)
    if contents is None:
        raise RuntimeError("expected one linked reply, one Matrix result, and a complete audit file")
    save(f"{job}-receipts.json", {"acceptance": admission, "result": result,
                                  "elapsed_seconds": round(time.monotonic() - start, 3)})
    (evidence / filename).write_text(contents)

def baseline():
    name = "c1-opencode-baseline"
    subprocess.run([binary, "run", name, "--project", project, "--profile", "free-worker",
                    "--harness", "opencode", "--mode", "terminal", "--model", "fae/gemma4:e4b"],
                   check=True, timeout=30)
    path = "/api/agents/" + name
    start = time.monotonic()
    while time.monotonic() - start < 120:
        target = request(path)
        if target["state"] == "idle":
            break
        time.sleep(1)
    else:
        raise RuntimeError("OpenCode baseline did not reach idle")
    filename = "cycle1-baseline.md"
    marker = f"Cycle 1 baseline receipt: {filename}"
    prompt = (f"Audit local resources using nproc, /proc/meminfo, and tmx status. Write CPU, RAM and tmx "
              f"daemon readings to {filename}. Use thread_add with kind result and text {marker!r}. "
              f"Use the tmx inbox tool to find this message ID, then use the tmx reply tool to return {filename} as a linked reply.")
    sent = request("/api/messages", {"to": target["id"], "body": prompt})
    start = time.monotonic()
    while time.monotonic() - start < 290:
        if contents := audit_effects(target, sent["id"], marker, filename):
            save("baseline.json", {"delivery_id": sent["id"], "model": target["model"],
                                   "elapsed_seconds": round(time.monotonic() - start, 3)})
            (evidence / filename).write_text(contents)
            return
        time.sleep(1)
    raise RuntimeError("OpenCode baseline did not produce the linked reply, Matrix result and audit file")

completed(wait("startup", lambda rows: find(rows, "result")))
failed = False
for job, restart in (("pilot", False), ("restart", True), ("d1", False)):
    try:
        audit(job, restart)
    except Exception as error:
        failed = True
        save(f"{job}-failure.json", {"error": str(error)})
        print(f"{job} failed: {error}", file=sys.stderr)
    finally:
        save("recovery-events.json", receipts())
try:
    baseline()
except Exception as error:
    failed = True
    save("baseline-failure.json", {"error": str(error)})
    print(f"baseline failed: {error}", file=sys.stderr)
if ollama_snapshot("after") != digest:
    raise RuntimeError("resident model digest changed during the pilot")
sys.exit(int(failed))
PY
test_status=0
go -C "$source" test -count=1 -v ./internal/fleet ./internal/api \
    -run '^(TestFleetRecoveryReceiptRejectsStaleProcessAfterRestart|TestRecoveryEventsRoutesAndWebSocketScope)$' \
    2>&1 | tee "$evidence/recovery-fixtures.txt" || test_status=$?
if (( pilot_status || test_status )); then
    exit 1
fi
