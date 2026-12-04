# Native team rehearsal

Build `go build -o local-team ./cmd/local-team` and pass that binary to `scripts/local-team-run.py`. The runner creates a fresh output directory, stages the job in `work/`, and keeps the isolated tmx database and journal in `tmx/`. Five native seats share one project and its Matrix thread. The coordinator routes handoffs through tmx mail under the sender seat's identity. Its ledger records message IDs, the matching native admission receipt and turn IDs, and role replies. Model and tool counts include only turns with a matched native result. The lead can approve integration and then mark the job done. A tenth unsuccessful round or the wall deadline ends the run.

```sh
python scripts/local-team-run.py fixtures/local-team/status-summary /path/to/new-run \
  --binary ./local-team --config fixtures/local-team/fae-runner.json
```

A job stages only `task.md` and `inputs/`. Reference solutions, rubrics and hidden tests stay outside the team folder. A supplied `SHA256SUMS` is checked before staging. An optional operator-owned `hidden_test.py` receives the absolute staged workspace path after tmx shuts down. Its exit status determines verified success in the collected result. The team workspace contains no copy of the root hidden checker. The team can inspect files with its native tools. General shell command execution is unavailable to these seats.

Set `TMXG_LOCAL_BASE_URL` and `--model MODEL` for an OpenAI-compatible endpoint. The runner script also accepts `--endpoint BASE/v1` (or a config endpoint) and sets the variable for that run. The report reads llama.cpp's `timings` when the server supplies them. For an Ollama server, `--ollama-timings` uses the same server's native `/api/chat` route for prompt and decode durations. Missing timings and usage stay null. Waiting is the task wall time left after measured prompt, decoding and tools. Each seat uses the same task wall denominator. Useful tokens count the integrator's final reply on a lead-approved run, with reported reasoning tokens deducted. When the reply references a separate artifact, this measures the reply only. Model turns count model requests, including tool-follow-up requests. Hidden checking is timed separately.

The output directory has `team-result.json`, logs, the shared workspace and the retained tmx evidence. The script returns nonzero for a failed run or a failed hidden test.

## Five-slot smoke

Run the fit fixture with `--fit-smoke` at the start of the Mab window. The runner sends all five tmx mails before it waits for any reply. Each seat must read the shared marker. The maker and integrator also write separate marker artifacts. The result requires five overlapping model requests. The server's slot and memory readback is separate evidence for the live GX10 fit. In fit mode, the aggregate phase durations sum seat time, and team waiting is omitted because the requests overlap.

```sh
python scripts/local-team-run.py fixtures/local-team/fit /path/to/new-fit-run \
  --binary ./local-team --endpoint http://127.0.0.1:11449/v1 --model bonsai-q2_0 --fit-smoke
```

For the curated tmx bug fix, pass `--go-hidden internal/api/adopt_test.go '^TestHarnessesDiscoverAdoptRoutes$'`. The runner overlays the evaluator's file from `hidden-test/` during the post-run Go test. The submitted files stay as the team left them. Run this invocation through a build slot on shared machines.
