from pathlib import Path
import sys

actual = Path(sys.argv[1], "answer.txt").read_text(encoding="utf-8").splitlines()
expected = ["Selected: 10:15", "Minutes: 45"]
if actual != expected:
    raise SystemExit(f"expected {expected!r}, got {actual!r}")
print("Schedule selection and duration match")
