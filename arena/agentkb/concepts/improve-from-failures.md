---
id: improve-from-failures
title: Improve an agent from its failures without training on the test
summary: Hold back some scenarios before reading any failure, edit the prompt against the others, then run the held-back ones once and gate on promptarena compare --require-gain. Propose the change as a reviewed diff.
tags: [testing, improvement, holdout, compare]
---

Editing a prompt until the scenarios pass, with those same scenarios as the goal, teaches
the prompt the test. It looks better and isn't. So keep some scenarios back, and judge
the change on those.

1. **Use a real provider.** A mock replies from a script, so a prompt edit changes
   nothing. Runs cost money: show the user `promptarena run --estimate` and agree on a
   `--max-cost` first.
2. **Hold scenarios back before you read any result.** Label about 30% of them, at least
   5 and better 10 or more. Variants of one case go on the same side. If scenarios
   already carry the label, keep that split.

   ```yaml
   metadata:
     name: refund-late-order
     labels:
       split: holdout
   spec:
     trials: 5        # on every scenario: one run of an agent says little
   ```

3. **Run both sides with the original prompt.** `--scenario` takes a comma-separated list.
   Send the held-out output to a file and **don't open it, its results or the held-out
   scenario files** while you work on the prompt. `run --ci` exits 1 when a scenario
   fails, which is expected here.

   ```bash
   promptarena run --ci --scenario <held-out> --formats json --out out/holdout-before > holdout-before.log 2>&1
   promptarena run --ci --scenario <the others> --formats json --out out/practice-before
   ```

4. **Work on the others.** Read the transcripts and messages of the failed checks in
   `out/practice-before`, and say what causes the failures before you edit. Change the
   prompt's `system_template` or a fragment. Write the general rule the agent missed, not
   the answer to one scenario. Run the same scenarios into a new directory and see what
   moved with `promptarena compare out/practice-before out/practice-1`. A few rounds are
   enough.
5. **Run the held-out scenarios once**, with your best version, and compare:

   ```bash
   promptarena run --ci --scenario <held-out> --formats json --out out/holdout-after > holdout-after.log 2>&1
   promptarena compare out/holdout-before out/holdout-after --holdout-label split=holdout --require-gain --out out/comparison
   ```

   Exit 0 means that the pass rate rose by more than chance explains. Exit 1 means that
   it didn't, and 3 that there was too little to tell from. After a 1 or a 3, report that.
   Don't adjust the prompt and try the same held-out scenarios again: each retry is another
   chance to pass by luck, and what you learned from them is no longer unseen.
6. **Propose, don't apply.** Give the user a diff or a pull request with the cause you
   found, `out/comparison/comparison.md` and what the runs cost. Point out any scenario
   marked `now fails`.

**Never change a check**, a threshold, a scenario or a mock tool result to make a run
pass. If a check looks wrong, tell the user and leave it as it is.
