# CARA: Cache-Aware Runtime for Agents

CARA is a small coding-agent harness in Go. It gives a task to DeepSeek Flash through the Respan gateway, runs the tools the model asks for, and repeats until the task is done or a limit is reached. It uses only the Go standard library.

The included task, [`tasks/loco-notes.md`](tasks/loco-notes.md), asks the model to build, test and run a Notes REST API with a browser frontend in Rust, using [Loco](https://loco.rs). The design goal is a high prompt cache hit rate over a cold run.

This branch continues the version submitted on `main`. Two of its measured runs matter most. Both completed the task and passed the independent check:

| | Commit | Cache hit rate | Turns | Estimated cost |
|---|---|---|---|---|
| Run 4, whose app and logs are the reference here | `a815f27` | **98.66%** | 78 | $0.087 |
| Run 5, the current code | `bfdecbb` | **96.68%** | 59 | $0.121 |

The app built by run 4 is in [`notes_api/`](notes_api), unedited. [WRITEUP.md](WRITEUP.md) explains the results, including why the newer run scored lower. [POST_SUBMISSION.md](POST_SUBMISSION.md) compares all five runs and lists what changed since the submission.

## Build and test

Requires the Go version in [`go.mod`](go.mod) and macOS or Linux.

```bash
go build -o cara ./cmd/cara
go test ./...
```

The tests use local mock servers. They need no API key and cost nothing.

## Run

The Notes task also needs Rust and two command-line tools. These are the versions the measured runs used, with Rust 1.100.1:

```bash
cargo install loco --version 1.4.0
cargo install sea-orm-cli --version 2.0.4
```

Then:

```bash
export RESPAN_API_KEY=...   # never stored or logged by CARA
./cara -task tasks/loco-notes.md -workspace ~/cara-notes -budget 0.50 \
  -strict-usage -verify 'cd notes_api && cargo test'
```

The workspace must be new or empty, so everything in it afterwards was made by that run. It must also be outside the directory CARA is started from, which commands cannot read.

| Flag | Default | Meaning |
|---|---|---|
| `-task` | required | File with the task |
| `-workspace` | required | Directory the model works in |
| `-endpoint` | `gateway` | `gateway` or `passthrough` |
| `-budget` | `5` | Most this run may spend, in US dollars; 5 is also the maximum |
| `-max-turns` | `150` | Model replies before giving up |
| `-max-output-tokens` | `16000` | Limit for one reply, reasoning included |
| `-context-threshold` | `150000` | Compact the conversation at about this many tokens; at most 300000 |
| `-command-timeout` | `20m` | Longest a shell command may run |
| `-deny` | none | Directory that shell commands may not read; repeatable |
| `-verify` | none | Shell command, run in the workspace, that must succeed before the task counts as complete |
| `-strict-usage` | off | Stop when a reply's token usage is missing or inconsistent |
| `-runs` | `runs` | Where run logs go |
| `-ledger` | `~/.cara/respan-spend.jsonl` | Spending record shared by all runs |

To repeat a measured run, build the commit listed for it. Model replies vary, so turns and hit rate will too. The measured runs used a longer `-verify` command that ran the tests on a temporary copy of the app, and `-deny` for the folders of earlier runs.

Exit status: `0` the model reported the task complete, `1` the run ended without completing it, `2` the run never started.

Without `-verify`, `0` only means the model said it was done. With it, CARA runs the command itself. If it fails, the model gets the output and can fix the problem; after three failed checks the run ends as failed.

To start the included app, then open http://localhost:5150:

```bash
cd notes_api && cargo loco start
```

## Architecture

```
cmd/cara          flags, setup, exit status
internal/agent    the loop, system prompt and context compaction
internal/llm      Respan client and message types
internal/tools    the tools and the command sandbox
internal/budget   spending limits
internal/runlog   logs and final metrics
```

One turn:

1. Compact the conversation if it is over the threshold.
2. Encode the request and reserve the most it could cost. Stop if that could break the budget.
3. Send it, log the reported usage and replace the reservation with the cost worked out from it.
4. Append the model's message unchanged.
5. Run every tool call and append one result for each.

The run ends when a reply starts with `TASK COMPLETE` (and the `-verify` command, if any, succeeds) or `TASK FAILED`, or at a limit, an error or an interruption. If the model stops without either phrase, it is reminded, up to three times in a row.

## Tools

| Tool | Behavior |
|---|---|
| `read` | Numbered lines, with offset and limit; refuses binary files |
| `write` | Creates or overwrites a file |
| `edit` | Replaces a string that must occur exactly once |
| `bash` | Runs a command with a timeout, 2 minutes by default |
| `grep`, `find`, `ls` | Search and list files |
| `web_search` | Up to three results from Exa |

- **Errors go back to the model as text**, including malformed or missing arguments and unknown tools, so it can correct itself. Whether a call failed is recorded separately and never guessed from that text.
- **Output is capped at 8,000 bytes** per result. The start and the end are kept, because build errors usually come last.
- **Output is tidied before it is cut.** Color codes, Cargo's lines about each crate and library frames in Rust backtraces are left out, and a long directory shared by `grep` results is shown once. Errors, warnings, the name and result of every test, test counts and the project's own stack frames stay. `read` always shows a file as it is.
- **A failure anywhere in a pipeline counts**, so `cargo test | tail` cannot hide one.
- **Repeated failures are pointed out.** When a call fails in the same way three times, even with edits in between, the result says so. A different error starts the count again.
- **File tools stay in the workspace.** Symlinks are resolved before the check.
- **`bash` runs in its own process group**, so a timeout kills its children too. A command that writes more than 100 MB is stopped. Servers left running are stopped when the run ends, including after Ctrl-C or a closed terminal.
- **Commands get an allowlist of environment variables**, so the API key is not passed to them, and it is removed from tool output.
- **On macOS, commands run in the system sandbox.** They cannot read common credential locations, the directory CARA was started from or `-deny` directories. They can write only to the workspace, Cargo's caches and temporary directories, so `cargo install` needs `--root` inside the workspace. On other systems there is no sandbox, and CARA prints a warning.

**The sandbox limits accidents; it does not contain hostile code.** Other files you can read stay readable, the network is open, and a command that tries can signal your other processes, start programs outside the sandbox or read the API key from CARA's own process. For untrusted tasks or repositories use a virtual machine, and set a spending limit on the key.

**Search backend:** Respan's documentation describes no web search for DeepSeek models, and DeepSeek's own search API needs a DeepSeek key. CARA uses Exa's public MCP endpoint, which is free and needs no key. It receives only the search query.

## Respan integration

| `-endpoint` | Base URL | Model |
|---|---|---|
| `gateway` | `https://gateway.respan.ai/v1` | `deepseek/deepseek-flash` |
| `passthrough` | `https://api.respan.ai/api/deepseek/v1` | `deepseek-flash` |

These are the only addresses the key can be sent to, and redirects are refused.

Cache numbers come from `prompt_cache_hit_tokens` and `prompt_cache_miss_tokens` in each response. A missing field is recorded as missing, never as zero. The hit rate is computed from totals over the whole run:

```
sum(hit) / (sum(hit) + sum(miss))
```

Each run writes a directory under `runs/`:

- `usage.jsonl`: one line per request, with the unmodified usage JSON, the Respan log ID and the estimated cost
- `transcript.jsonl`: the settings and tool definitions, every message and compaction, and the outcome and duration of every tool call and check
- `summary.json`: the final metrics and the commit CARA was built from

Only you can read these files. They contain everything the model read, so check them before sharing.

## Budget safeguards

- **Reserve, then settle.** Before each request CARA sets aside its worst case: every byte of the request counted as an uncached token, plus the full output limit. Afterwards the reported usage replaces it.
- **Unclear costs count in full.** After a 5xx, a lost connection or a reply without complete token counts, the whole reservation stays counted.
- **Retries are limited and budgeted.** At most three per turn, only for rate limits, server errors, lost connections and unusable or interrupted replies. Each needs its own reservation.
- **$5 across all runs.** The ledger is shared, locked while in use and written to disk before each request. If it cannot be read or written, CARA stops.

Costs are estimates from DeepSeek's peak list prices, not Respan's bill. Only a spending limit on the Respan key itself is a hard guarantee.

## Cache optimization

DeepSeek gives a discount on the part of a request that repeats an earlier one from the start. CARA keeps that part as long as possible:

- The system prompt and tool definitions are constants in a fixed order.
- History is only appended to between compactions.
- Assistant messages go back as received, including `reasoning_content` and tool call IDs.
- Time, cost and turn numbers never appear in a message.
- Tool results are capped, because each new token is a miss the first time it is sent.

A test checks byte for byte that each request repeats all earlier messages and tool definitions.

## Context compaction

When the conversation passes the threshold, older steps are replaced by one progress record:

```
before: system, task, old steps..., recent steps...
after:  system, task, progress record, recent steps...
```

- **Kept unchanged:** the tools, system prompt, task and most recent steps, up to about a quarter of the threshold.
- **Recorded:** files written, commands with their outcome, errors and what the model said. File contents are left out because they can be read again.
- **No model call.** Fixed rules build the record, so it costs nothing and the same history gives the same record.
- **Tool calls stay with their results**, because the API rejects one without the other.

Rewriting old messages costs cache hits: the next request can reuse only the tools, system prompt and task. CARA therefore compacts rarely, removes a lot at once, and skips it when it would save less than a quarter. Run 5 compacted once: about 152,000 tokens became 33,000, and 30,414 of those were misses. Each compaction is logged with its size before and after, and the next request is marked `after_compaction` so the effect can be measured.

To see it on mock data:

```bash
go test ./internal/agent -run Compaction -v
```

## Known limits

- A stopped run cannot be resumed.
- Cargo is quiet except in commands that contain `cargo test`. Tests started another way, such as from a script, print dots instead of names.
- Compaction keeps a short form of older steps, so details can be lost.
- The sandbox is macOS only, and no protection against hostile code.
- If CARA itself is killed with `SIGKILL`, servers the model started keep running.
- `edit` and `write` are not atomic: a crash in the middle of one can leave a partial file.
