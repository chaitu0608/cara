# CARA (Cache-Aware Runtime for Agents): write-up

## Results

One cold run of `tasks/loco-notes.md`, from an empty workspace.

| Metric | Value |
|---|---|
| Cache hit rate | **97.40%** (3,248,896 hit / 86,795 miss) |
| `cargo test` | 36 passed, 0 failed, in two separate runs |
| Server and curl checks | Passed: create 201, list, get and update 200, delete 204, missing or deleted note 404 |
| Browser frontend | Page, script and stylesheet served with 200. The run checked the code and its API calls, but did not click through it in a browser |
| Estimated cost (peak list prices) | $0.0851 |
| Cost in Respan's logs | Not compared; every request's log ID is in `usage.jsonl` |
| Turns | 50, with 82 tool calls and no failed or retried requests |
| Input / output tokens | 3,335,691 / 32,935 |
| Wall-clock time | 419 seconds |
| Compactions | 0 |

**Generated app:** [`notes_api/`](notes_api), exactly as the run left it, without build output.

**Logs:** [`runs/20261222-225707/`](runs/20261222-225707).

**Endpoint:** the Respan gateway, `https://gateway.respan.ai/v1`, with model `deepseek/deepseek-flash`. The cache numbers are `prompt_cache_hit_tokens` and `prompt_cache_miss_tokens` from each response, summed over the run. All 50 replies included them.

**Web search:** Exa's public endpoint, which is free and needs no key. The model did not use it in this run; it read the framework's documentation and source on disk instead.

**How cold the run was:** the first request reported 0 cached tokens and 2,341 misses, so the run did not start from a warm cache.

## What raised the hit rate

- **A fixed prefix.** The system prompt and tool definitions never change, and nothing volatile is put in them.
- **Append-only history.** Every request repeats the previous one and adds to the end. Assistant messages go back as received, with their reasoning.
- **Bounded tool output.** New tokens are misses once, so each result is capped at 8,000 bytes.

The number of turns also matters. New content is a miss once and can be a hit on every later turn, so a short run has a lower ceiling than a long one. I did not add turns or padding to raise the score.

Observed:

- The hit rate was 93.84% over turns 1-25 and 98.85% over turns 26-50.
- Tool results caused about 81,800 of the 86,795 misses. The first request caused 2,341, and the rest is rounding, because hits came in blocks of 128 tokens.
- The model's own replies were cached by the next turn, so writing code cost almost no misses.
- The largest misses were 6,462 tokens of framework documentation (turn 8), 4,732 of generated project code and framework search results (turn 11), and 4,376 mostly from the server's startup log (turn 45).

## Context compaction

At about 150,000 tokens, older steps are replaced by a short record of files, commands and errors, built by fixed rules without a model call. The tools, system prompt, task and recent steps stay unchanged.

This lowers the hit rate for one request, because only the tools, system prompt and task can still be reused. Later requests are smaller and build up hits again. A high threshold keeps this rare.

In this run it was not triggered: the largest prompt was 115,659 tokens. Replaying the usage log with a threshold of 100,000 suggests one compaction would have lowered the overall rate to about 95.6%. That is an estimate, not a measurement. Compaction itself is tested with a low threshold and mock replies.

## What failed

- **Search:** DuckDuckGo's HTML page, used by my earlier prototype, answered with a bot check, so I replaced it.
- **Cache accounting:** the prototype counted missing cache fields as zero hits. CARA reports them as missing.
- **Failed build:** the first `cargo test` did not compile because of a missing import (`ActiveValue`). The model read the error, fixed it with one edit, and the next run passed.
- **Hidden exit status:** that failed build was reported as `exit 0`, because the model piped it into `tail` and the shell returns the status of the last command. The model noticed the error text, but the harness should not rely on that.
- **Truncated output:** 14 results reached the 8,000-byte cap, and the model later printed some of those files again.

## What I would do next

- Check the generated app automatically before accepting `TASK COMPLETE`.
- Report a failure anywhere in a shell pipeline, not only in its last command.
- Remove Cargo progress lines and terminal color codes from command output.
- Resume a stopped run from its transcript.
- Compare estimated cost with Respan's logs automatically, using the saved log IDs.
- Repeat the run at several compaction thresholds to measure the trade-off.
