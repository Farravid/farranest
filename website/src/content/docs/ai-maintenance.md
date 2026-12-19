---
title: Maintained with AI
description: How AI helps maintain Farranest, what it may do, and what only a person can.
---

Farranest is maintained by one person with the help of AI. This page says plainly what the AI does so you can judge the project.

## What the AI does

Workflows in `.github/workflows` call Claude Code through `anthropics/claude-code-action`:

| Workflow | Triggered by | What it does |
|---|---|---|
| `ai-triage` | A new issue from a trusted author, or the `ai:triage` label | Labels the issue by type, area and priority, looks for duplicates and asks for missing information. |
| `ai-reproduce` | A bug issue from a trusted author, or the `ai:reproduce` label | Writes a failing Go test (only `*_test.go` files), pushes it to a branch and comments with the result. |
| `ai-implement` | The `ai:implement` label | Makes a minimal change with tests on a branch and opens a pull request marked `ai:authored`. |
| `ai-review` | A pull request from a trusted author, or the `ai:review` label | Leaves inline comments and a summary with a risk level. |
| `claude` | `@claude` in a comment from a trusted author | Answers or implements what was asked. |

## What it may not do

- **It never merges, approves or closes.** Those commands are not in its toolset. A person merges every pull request, including the ones the AI opened, and a person merges the release pull request that publishes a version.
- **Only trusted people start it.** "Trusted" means the repository owner, members and collaborators, or a label that only someone with triage rights can add. An issue or comment from a stranger is never an instruction to the AI.
- **Text from others is data.** Titles and bodies are never put into scripts or prompts. Prompts carry only issue and pull request numbers. `ai-implement` and `ai-reproduce`, which run tests with a write token, read the issue and only the comments of the owner, members and collaborators, taken when the workflow starts.
- **Its own branches only.** The workflows that can push are limited to their own branches (`ai/issue-N`, `ai/repro-N`, `claude/*`). No toolset has a command that pushes to `dev` or `main`, and its pull requests target `dev`.
- **Narrow tools.** Each workflow lists the commands the AI may run, with no unrestricted shell, no web access, a fixed number of turns and the least permissions GitHub gives the job.
- **It skips cleanly** when no credentials are configured. A fork or a self-hosted copy simply has no AI workflows running.

## Provider

The provider is set in one file, `.github/actions/claude/action.yml`. Replacing it with a local model means changing that file and the secret name, not the workflows.

## For contributors

AI-written pull requests are held to the same rules as any other, and so is yours. See [Contributing](../contributing/). The repository has an `AGENTS.md` and a `CLAUDE.md` that tell coding agents how to work in it.
