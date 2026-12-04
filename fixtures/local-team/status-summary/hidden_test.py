from pathlib import Path
import sys

actual = Path(sys.argv[1], "answer.txt").read_text(encoding="utf-8").splitlines()
expected = ["Green: alder, orchid", "Red count: 2"]
if actual != expected:
    raise SystemExit(f"expected {expected!r}, got {actual!r}")
print("Both status summary lines match")
