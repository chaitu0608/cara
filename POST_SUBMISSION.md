# Post-Submission Engineering Experiments

This branch holds work done alongside and after the submission. It supplements the submission and does not replace it.

- **Submission:** commit `be1d127` on `main`, unchanged. GitHub recorded its pushes on 22 December 2026 at 23:38:54 and 23:42:56 IST.
- **Deadline:** 22 December 2026, end of day IST.
- **Before the deadline:** run 2 (started 23:41) and the commits up to `a00a453`, which existed only locally.
- **After the deadline:** commit `c9bebf8` (00:00:10 on 23 December) and later ones, runs 3 to 5, and the publication of this branch.

## Measured runs

All five used the same task text, model and endpoint, and an empty workspace. No request failed or was retried. Costs are estimates from peak list prices and total $0.48.

| | Run 1 (submitted) | Run 2 | Run 3 | Run 4 | Run 5 |
|---|---|---|---|---|---|
| Source | `e4c957d` | `7d8f0ed` | `c9bebf8` | `a815f27` | `bfdecbb` |
| Started (IST) | 22 Dec 22:57 | 22 Dec 23:41 | 23 Dec 00:05 | 23 Dec 01:26 | 23 Dec 01:55 |
| Cache hit rate | 97.40% | 97.52% | **98.70%** | 98.66% | 96.68% |
| Rate at turn 49 | 97.35% | 97.52% | 97.08% | **97.56%** | 96.85% |
| Uncached tokens | 86,795 | 62,059 | 75,449 | **58,011** | 148,376 |
| Input tokens | 3,335,691 | **2,499,691** | 5,790,905 | 4,340,379 | 4,462,744 |
| Output tokens | **32,935** | 36,896 | 45,871 | 36,761 | 42,091 |
| Turns | 50 | **49** | 90 | 78 | 59 |
| Tool calls | 82 | **79** | 118 | 100 | 133 |
| Estimated cost | $0.085 | **$0.078** | $0.112 | $0.087 | $0.121 |
| Wall-clock time | 419 s | 409 s | 491 s | 467 s | **383 s** |
| Compactions | 0 | 0 | 0 | 0 | 1 |
| First request, cached tokens | 0 | 0 | 0 | 0 | 384 |
| App tests passed | 36 | 35 | 38 | 37 | 37 |
| App defect found later | none | none | time zone missing | none | none |

- Run 3 stores `created_at` without a time zone, so its page shows the wrong local time. That is why run 4 is the reference, although run 3's rate is slightly higher.
- Run 2 was cheapest and needed the fewest turns.
- I ran the tests and one HTTP check on a copy of every app. Runs 1 and 2 accept an empty title, which the task did not forbid. I also used the apps of runs 1, 4 and 5 in a browser.
- Run 2's source was committed after it started. Its code, prompt and task files match `7d8f0ed` exactly.
- Logs for each run are in [`runs/`](runs), in the order of the table. Transcripts are not published because they contain everything the model read and its reasoning. The app of run 1 is on `main`, and the app of run 4 is in [`notes_api/`](notes_api).

## What changed since the submission

- **Correct state:** tool failures are recorded as values instead of being guessed from text. Failures in a pipeline count. Missing token counts are never read as zero.
- **Independent check:** `-verify` runs a command after `TASK COMPLETE`. A failure goes back to the model.
- **Spending:** `-strict-usage` stops the run when usage is missing or inconsistent, and the full reservation stays counted.
- **Less noise:** color codes, crate lines and library stack frames are removed before output is cut.
- **Compaction:** errors and failed checks stay marked as failures in the progress record.
- **Safety:** the API key is removed from output before cutting, and servers are stopped after a hangup.

## Two corrected findings

**Test names.** I first read run 3's work after its tests passed as wasted. It was not: those 28 passing tests did not include the new Notes tests, because their file was not part of the build. Quiet Cargo output, added to save tokens, had hidden this. `cargo test` now always names each test (`8760c7e`).

**Completion reminder.** In run 4 the model delivered a full report without `TASK COMPLETE`, was told to continue and repeated its checks. The reminder now asks only for the closing words if the work is verified, and to continue if a check is missing or failed (`bfdecbb`).

In run 5 the model saw its Notes tests by name at the first passing test run and finished 11 turns later, compared with 25 in run 4. One run does not prove the cause. The reminder was not needed in run 5, so that change is tested only offline.

## Source and limits

The current Go code is that of run 5, `bfdecbb`. Later commits change only documents, logs and the included app. The reference run 4 used `a815f27`, four code commits earlier.

- Each version was measured once, and the model's behavior varies between runs.
- The spending limit is CARA's own estimate. Only a limit on the Respan key is a hard guarantee.
- The sandbox works only on macOS and limits accidents, not hostile code.
- Recovery from a failed check, retries and the strict-usage stop never happened in a live run. They are tested only with mock replies.
