#!/usr/bin/env python3
"""Stage one isolated tmx team run and independently check its output."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time


def verify_manifest(job):
    manifest = job / "SHA256SUMS"
    if not manifest.is_file():
        return
    expected = {}
    for line in manifest.read_text(encoding="utf-8").splitlines():
        digest, mode, name = line[:64], line[64:66], line[66:]
        if mode not in ("  ", " *") or not name:
            raise ValueError(f"invalid SHA256SUMS entry: {line!r}")
        if name in expected:
            raise ValueError(f"duplicate fixture in manifest: {name}")
        expected[name] = digest.lower()
    actual = {
        p.relative_to(job).as_posix(): hashlib.sha256(p.read_bytes()).hexdigest()
        for p in job.rglob("*") if p.is_file() and p != manifest
    }
    if actual != expected:
        raise ValueError(f"fixture files do not match {manifest}")


def stage_job(job, work):
    work.mkdir()
    shutil.copy2(job / "task.md", work / "task.md")
    inputs = job / "inputs"
    if inputs.exists():
        shutil.copytree(inputs, work / "inputs")


def hidden_command(args, job, output, work):
    if args.go_hidden:
        relative, pattern = args.go_hidden
        target = (work / "inputs" / relative).resolve(strict=True)
        if not target.is_relative_to(work / "inputs") or target.suffix != ".go":
            raise ValueError("the overlay target must be a Go file under inputs/")
        hidden = (job / "hidden-test" / target.name).resolve(strict=True)
        if not hidden.is_file():
            raise ValueError(f"expected hidden Go test: {hidden}")
        overlay = output / "hidden-overlay.json"
        overlay.write_text(json.dumps({"Replace": {str(target): str(hidden)}}), encoding="utf-8")
        package = "./" + target.parent.relative_to(work / "inputs").as_posix()
        return ["go", "test", "-json", "-count=1", "-overlay", str(overlay), "-run", pattern, package], work / "inputs"
    checker = job / "hidden_test.py"
    if checker.is_file():
        return [sys.executable, str(checker), str(work)], work
    return None, None


def go_check_ran(log_path):
    for line in log_path.read_text(encoding="utf-8", errors="replace").splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        if event.get("Action") == "pass" and event.get("Test"):
            return True
    return False


def run(args):
    job = args.job.resolve(strict=True)
    output = args.output.resolve()
    binary = args.binary.resolve(strict=True)
    if output == job or job in output.parents:
        raise ValueError("the run directory must be outside the source job")
    if not (job / "task.md").is_file():
        raise ValueError("the job must contain task.md")
    for path in job.rglob("*"):
        if path.is_symlink() or not (path.is_file() or path.is_dir()):
            raise ValueError(f"expected an ordinary job file or directory: {path}")
    verify_manifest(job)
    output.mkdir(parents=True)
    work = output / "work"
    stage_job(job, work)
    check_cmd, check_cwd = hidden_command(args, job, output, work)
    command = [
        str(binary), "-work", str(work), "-state", str(output / "tmx"),
        "-model", args.model,
        "-budget", args.budget, "-max-tokens", str(args.max_tokens),
    ]
    if args.fit_smoke:
        command.append("-fit-smoke")
    if args.ollama_timings:
        command.append("-ollama-timings")
    env = os.environ.copy()
    if args.endpoint:
        env["TMXG_LOCAL_BASE_URL"] = args.endpoint
    with (output / "runner.log").open("w", encoding="utf-8") as log:
        team = subprocess.run(command, stdout=log, stderr=subprocess.STDOUT, check=False, env=env)
    receipt = work / "team-result.json"
    if not receipt.is_file():
        raise RuntimeError(f"team exited {team.returncode} without a result; see {output / 'runner.log'}")
    result = json.loads(receipt.read_text(encoding="utf-8"))
    if check_cmd and result["success"] and team.returncode == 0:
        started = time.monotonic()
        check_log = output / "hidden-test.log"
        with check_log.open("w", encoding="utf-8") as log:
            try:
                check = subprocess.run(
                    check_cmd, cwd=check_cwd, stdout=log,
                    stderr=subprocess.STDOUT, timeout=args.check_timeout, check=False,
                )
                result["verification"] = {"passed": check.returncode == 0, "exit_code": check.returncode}
            except subprocess.TimeoutExpired:
                result["verification"] = {"passed": False, "status": "timeout"}
            except OSError as exc:
                print(exc, file=log)
                result["verification"] = {"passed": False, "status": "checker_error"}
        if args.go_hidden and result["verification"]["passed"] and not go_check_ran(check_log):
            result["verification"].update(passed=False, status="no_passing_test")
        result["verification"]["seconds"] = time.monotonic() - started
        result["team_reported_success"] = True
        result["success"] = result["verification"]["passed"]
    (output / "team-result.json").write_text(
        json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
    )
    print(output / "team-result.json")
    return 0 if result["success"] and team.returncode == 0 else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("job", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--config", type=Path)
    parser.add_argument("--endpoint")
    parser.add_argument("--model")
    parser.add_argument("--budget")
    parser.add_argument("--max-tokens", type=int)
    parser.add_argument("--ollama-timings", action="store_true", default=None)
    parser.add_argument("--fit-smoke", action="store_true")
    parser.add_argument("--go-hidden", nargs=2, metavar=("TARGET", "TEST_PATTERN"),
                        help="overlay hidden-test/<TARGET basename> onto TARGET under inputs/ and run its package tests")
    parser.add_argument("--check-timeout", type=float, default=60)
    args = parser.parse_args()
    if args.check_timeout <= 0:
        parser.error("--check-timeout must be positive")
    try:
        settings = {"budget": "15m", "max_tokens": 1024, "ollama_timings": False}
        if args.config:
            settings.update(json.loads(args.config.read_text(encoding="utf-8")))
        for name in ("endpoint", "model", "budget", "max_tokens", "ollama_timings"):
            if getattr(args, name) is None:
                setattr(args, name, settings.get(name))
        if not args.model:
            parser.error("set the model with --model or --config")
        return run(args)
    except (ValueError, OSError, RuntimeError) as exc:
        print(exc, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
