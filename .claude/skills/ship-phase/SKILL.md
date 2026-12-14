---
name: ship-phase
description: Runs one phase of docs/PLAN.md end to end (plan, approval, implementation, verification, review, commits, PR, docs). Use when the user asks to ship, start or continue a phase, or types /ship-phase.
argument-hint: "[phase-number]"
---

Ship phase $ARGUMENTS of docs/PLAN.md. If no number was given, use the first phase with unchecked tasks.

1. **Read.** Read CLAUDE.md, docs/PLAN.md, docs/PROGRESS.md and the SPEC sections the phase cites.
2. **Check the previous phase.** Run `gh pr list --state open --json number,title`. If an earlier phase's PR is still open, say so and stop, unless this phase is marked ∥ with that one.
3. **Branch.** Run `git switch main && git pull --ff-only`, then `git switch -c phase-<N>-<slug>`, taking the slug from the phase title. If that branch already exists, this is a resumed phase: switch to it and continue from the "Exact next step" in PROGRESS.
4. **Plan.** Present a short plan: files to create or change, tests to add, the order of the planned commits, any human steps the phase needs (creating repos, recordings, choosing campaign apps), and risks. Wait for the user's approval, and edit nothing before it.
5. **Implement** in the planned commit order. Each commit includes the tests for what it adds. Make sure `make db` is running. After each logical change, run `make check`, then commit with the planned message. If you must deviate from a planned commit, keep the change atomic and note why for PROGRESS.
6. **Verify with evidence.** Run every verification command listed for the phase. Show each command and the relevant part of its output. Ask before any command that creates or changes something outside this repository: a GitHub repo, branch protection, a playground PR, a tag.
7. **Review.** Run the reviewer subagent on this phase. Fix every finding it reports, re-run `make check`, and commit each fix as a `fix:` or `test:` commit. Repeat until it reports no correctness gaps.
8. **Open the PR.**
   1. Run `git push -u origin HEAD`.
   2. Write the PR body to `.claude/state/pr-body.md`, with these sections: Summary, Acceptance criteria (each with the test that proves it), Verification (commands and output), Deviations, and Follow-ups.
   3. Run `gh pr create --title "Phase <N>: <title>" --body-file .claude/state/pr-body.md`.
9. **Wait for CI.** Run `gh pr checks --watch`. If a check fails, fix it in a new commit and push.
10. **Update docs.** Tick the phase's tasks in docs/PLAN.md and append a PROGRESS entry from the template. Commit it as `docs: update plan and progress for phase <N>`, then push.
11. **Stop.** Tell the user the PR is ready to review and merge with a merge commit, and name the next phase.

If usage runs low at any point:
1. Finish the current commit so the branch is green.
2. Write the PROGRESS entry with the exact next step.
3. Commit and push it, then stop.
