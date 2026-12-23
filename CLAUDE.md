# CLAUDE.md

Read [AGENTS.md](AGENTS.md) first. It is authoritative: how a plan runs, when to stop for the operator, and how a pull request lands.

## Claude Code specifics

- Slash commands are in [`.claude/commands/`](.claude/commands/).
- Sub-agents are in [`.claude/agents/`](.claude/agents/): `explorer` (read-only), `adversarial-reviewer` and `adversarial-reviewer-cross`.
- Skills are in [`.claude/skills/`](.claude/skills/): `dependabot-fixer`, `research` and `strategy-setup`.
