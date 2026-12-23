---
description: Run the plan's steps in order to the end. Stop only on a failed safety check or a real decision.
argument-hint: [optional — "step N" (or "task N") to start at a specific step]
---

Run the plan. [`AGENTS.md`](../../AGENTS.md) says where it lives, when to stop for the operator, and how the work lands.

**Argument (if any):** $ARGUMENTS

1. Read `AGENTS.md`, the plan and its `progress.md`.
2. Take the next unchecked step, or the one named above.
3. Check that the step is safe to start: nothing on the `AGENTS.md` stop list, nothing irreversible, no open decision, no bigger than planned, and a check that can run. If it fails, stop and say why. If it passes, start without asking.
4. Make the change and its tests, then run the checks. Fix what fails, reading the full error. After three failures of the same check, stop and report.
5. Mark the step done, add a line to `progress.md`, and commit.
6. Go back to 2 until no step is left.
7. Open the pull request, or one per step if the plan says so, land it as `AGENTS.md` says, and report what you checked and what you did not.
