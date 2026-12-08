---
name: swarma-board
description: Maintain a project task DAG, coordinate dependency-aware Git worktree development, and track reviewed changes across one or more repositories.
---

# Swarma Board

Use `swarma-board` to track work, dependencies, ownership, and delivery. One Lead
owns the DAG for each project. Put the local `.swarma-board/` at the repository
root for a single repo or at the product root above sibling repositories such
as `backend/` and `frontend/`. Use `--repo` to identify the repository each
element belongs to and `--blocked-by` to express dependencies across repos.
For a shared server project, use the same project ID and remote store across
all worktrees.

## Lead

1. Use `swarma-board info` to confirm the target. Add tasks with acceptance
   criteria and link each dependent to its prerequisite with
   `swarma-board link <ID> --blocked-by <BLOCKER_ID>`.
2. Attach shared specs, fixtures, and contracts with `resource add` for exact
   file content or `resource link` for a URI or repo-relative path.
3. Check `swarma-board frontier` for work ready to claim and
   `swarma-board plan --active` for phases and the critical path. Run
   `swarma-board diagnose` when the plan reports a problem.
4. Delegate independent work through the worker's runtime or Sanctuary when
   needed. Never spawn workers through `swarma-board`.

## Workers and delivery

1. Use one isolated Git worktree and branch per feature or task. Create it with
   `git worktree add -b <branch> <path>` in the task's repository.
2. From that worktree, use the provider's atomic operation
   `swarma-board claim <ID> --by <worker> --branch <branch>`. Proceed after the
   claim succeeds. Re-read the board after a conflict.
3. Implement the task, run its tests, and update progress as needed with
   `swarma-board check <ID> done <N>` and
   `swarma-board note <ID> "<text>" --author <worker>`. Create a signed commit
   with `git commit -S`, then mark
   `swarma-board status <ID> review --commit <sha> --note "<summary>"`.
4. Review and merge cleanly using the repository's normal Git workflow. Record
   the landed commit with `swarma-board status <ID> done --commit <sha>`.
   If handing back unfinished work, use `release` and leave a note as needed.

See the [CLI reference](references/cli.md) and the
[multi-repo walkthrough](references/workflow.md).
