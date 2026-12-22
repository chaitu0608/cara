# CARA (Cache-Aware Runtime for Agents): write-up

## Results

Each run built the whole application from an empty workspace, with no edits by hand.

| Metric | Run 4 (reference) | Run 5 (current code) |
|---|---|---|
| Cache hit rate | **98.66%** | **96.68%** |
| Tokens hit / missed | 4,282,368 / 58,011 | 4,314,368 / 148,376 |
| Input / output tokens | 4,340,379 / 36,761 | 4,462,744 / 42,091 |
| Turns / tool calls | 78 / 100 | 59 / 133 |
| Wall-clock time | 467 s | 383 s |
| Estimated cost (peak list prices) | $0.087 | $0.121 |
| Compactions | 0 | 1 |
| `cargo test`, server and curl checks | Passed (37 tests) | Passed (37 tests) |
| Source commit | `a815f27` | `bfdecbb` |

Run 4 is the reference because it has the highest rate of the runs whose app has no known defect, and the fewest uncached tokens. [`notes_api/`](notes_api) is its app. Afterwards I tested copies of both apps with curl and in a browser: create, edit, delete, reload and error messages work.

**Endpoint and cache numbers:** `https://gateway.respan.ai/v1`, model `deepseek/deepseek-flash`. The rate is total `prompt_cache_hit_tokens` over total hits and misses, taken from the usage in every response. Raw logs are in [`runs/`](runs). I have not compared the estimated cost with Respan's bill.

**Cold start:** run 4's first request had 0 cached tokens. Run 5's had 384, probably left from run 4. Counting them as misses gives 96.67%.

**Web search:** Exa's public endpoint, free and without a key. It works, but the model never chose to use it in a measured run.

## What raised the hit rate

- **A fixed prefix.** The system prompt and tool definitions never change and hold nothing volatile.
- **Append-only history.** Each request repeats the last one and adds to the end, so the model's own replies were cached by the next turn.
- **Less tool output.** New tool results are the main source of misses, so they are capped and build noise is removed. They came to about 81,800 tokens in the submitted run and 47,700 in run 4, but over 110,000 in run 5, where the model read much more.

**Part of the rate is run length.** Old content is a hit again on every turn, so a longer run scores higher. At turn 49 all five runs were between 96.9% and 97.6%. Run 4 was best there too, but most of its lead over the submitted 97.40% comes from its 78 turns. I added no turns or padding.

## Context compaction

At about 150,000 tokens, fixed rules replace older steps with a short record of files, commands and errors. The tools, system prompt, task and recent steps stay unchanged.

Run 5 is the only run that reached the threshold:

- The conversation shrank from about 152,000 to 33,000 tokens.
- The next request could reuse only the start: 2,560 hits and 30,414 misses. The request after it was 99% cached again.
- It happened at turn 54 of 59, too late to pay off. Without it I estimate a rate near 97.7% and about half a cent less cost.
- The model carried on correctly and finished the task.

Compaction protects the context limit. It lowers the hit rate, and only a long remaining run earns that back, so the threshold is high.

## What failed

- **Exploration varies a lot.** Runs 4 and 5 made their first edit at turns 39 and 42. Run 5 read more framework source, which filled the context and caused its lower rate. The prompt asks for narrow exploration, but that did not prevent it.
- **Too much compression hid evidence.** Quiet Cargo output showed dots instead of test names. In run 3 the model saw 28 tests pass, but its new Notes tests were not among them. It found this 10 turns later and fixed it. Every `cargo test` now shows them.
- **A reminder caused rework.** In run 4 the model reported its results without the words `TASK COMPLETE`, was told to continue and checked everything again. The reminder now asks only for those words.
- **Hidden exit status.** `cargo test | tail` reported success for a failed build in the submitted run. Failures in a pipeline now count.

## What I would do next

- Measure several runs per version. One run each cannot separate a change from the model's variation.
- Try compaction thresholds, and avoid compacting when a run is nearly done.
- Compare estimated costs with Respan's logs, using the saved log IDs.
