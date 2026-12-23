# AGENTS.md

Instructions for AI coding agents working in this repo. Claude Code reads it through [`CLAUDE.md`](CLAUDE.md).

Sherwood can trade real money. A session changes the code; the operator changes the running system.

## Rules

1. **Read the plan before `/work`.** If there is none, run `/plan` first.
2. **Run the whole plan.** `/work` runs its steps in order to the end, one at a time. It stops only when a step fails its safety check or needs a real decision.
3. **Verification must run.** Tests, lint and build come first. A model saying it looks right does not count.
4. **State is on disk.** Write what you did to the plan's `progress.md` as you go.
5. **Tests: fix the code first.** Update a test only when the step changed that behavior on purpose, and say so. Never weaken, skip or delete one to get green.
6. **Sub-agents read and review.** They don't write code.

## Always stop for the operator

- A deploy to the live system.
- Anything that places, changes or approves an order.
- Funding.
- Strategy files, risk limits and any other setting that changes how it trades.
- Any broker sign-in or credential. No agent signs in to a broker or tests against one.

## Plans

A plan is a numbered task in the maintainer's notes vault, outside this repo: `tasks/NNN-<slug>/`, holding `plan.md` and `progress.md`. In a checkout without the vault, it is `.harness/PLAN.md`, which `/plan` writes, with `.harness/progress.md`. The design is [`wiki/designs/sherwood.md`](wiki/designs/sherwood.md).

## Commands

They live in [`.claude/commands/`](.claude/commands/). An agent without slash commands reads the matching file. Where one disagrees with this file, this file wins.

- `/setup`: first-time scaffold.
- `/plan`: turn a brief into a plan. No code.
- `/work`: run the plan.
- `/review`: look for bugs in a change. No fixes.
- `/release`: checks before a release. It waits for the operator before it tags or publishes.
- `/bugfix`: report, analyze, fix, verify. Use it for a bug instead of `/plan` and `/work`.

## Checks

- `make` runs vet, lint, tests and build for the main module.
- In `brokerhelper/`: `python -m pytest`.
- In `v1/`: `go build ./...` and `go vet ./...`.

## Pull requests

- A pull request the session opened merges on green. Turn on Auto-fix where your app has it, and arm auto-merge with `gh pr merge --auto --squash <number>`.
- GitHub doesn't hold a merge for the Go vulnerability check. Wait until it passes before you arm. If it fails, fix what your change caused, or report what it found.
- Rebase a stale branch (`git fetch origin && git rebase origin/main`). Never merge `main` back into it.
- Never pass `--delete-branch` from a worktree.
- Nothing in this repo deploys on merge.

## Sessions a coordinator started

Don't open a question dialog. When you need a decision, end your turn with a section headed `Needs a decision`: the question, the options, your recommendation, and what is blocked.
