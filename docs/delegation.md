# Delegation

This is a small solo repo. Work in a single session by default: no file count, line count or directory triggers a delegation.

## When to Delegate

Delegate only when one of these holds and the exit criterion is clear and verifiable:

- The task splits into independent subtasks that can run in parallel. Keep concurrent edits in separate worktrees.
- An investigation would flood the session with output when only its conclusion is needed.

If the exit criterion is unclear, settle it with the user first.

## Spawn Prompt Contract

Every subagent prompt includes all four fields:

```
- Objective: {what specifically should the subagent accomplish?}
- Output format: {diff / report / table / verdict — be concrete}
- Tools to use: {subset of tools to prioritize}
- Boundaries: {files/modules/workflows this spawn MUST NOT touch}
```

Point the subagent at `docs/architecture.md` and `docs/conventions.md` when it reads or changes code.

## Escalation

| Trigger | Action |
|---------|--------|
| Same failure twice, cause unknown | Stop patching and run the `task-debug` skill |
| Design decision needed | Ask the user before proceeding |

## Applying Sub-Agent Output

- **Within the agreed scope** → verify and apply in the current cycle.
- **Outside the agreed scope** → file a `task-queue` GitHub issue. Never apply directly.
- **Contradicts a design doc** → report both options to the user. Do not choose.
