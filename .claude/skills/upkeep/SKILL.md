---
name: upkeep
description: Use when saving or pruning Claude memories for tyto, or when changing a skill in .claude/skills.
---

# Keep memories and skills useful

## Memories

The memory directory is the one the session's auto-memory instructions name; `MEMORY.md` there is its index.

- One fact per file, with the frontmatter the memory instructions give, and a body that gives the fact, then **Why**
  and **How to apply**. Link related memories as `[[name]]`. Add one index line per file.
- Before saving, look for a memory on the same subject and update it rather than add a second.
- Write absolute dates (`2026-12-08`), never "today" or "last week".
- Do not save what the repository records: code, commands, rules in `CLAUDE.md`, docs, git history. Save what
  cannot be derived: a preference, a correction, a decision and its reason.
- Curate after a correction, at the end of a long session, or when a memory contradicts the code:
  1. read the index and every file;
  2. check each claim against the repository (paths, commands, flags);
  3. update what drifted, delete what is wrong, merge files that state the same fact, and fix the index in the
     same pass;
  4. report each change.

## Skills

A skill is the shortest orientation and procedure a fresh context needs to do one class of task right first time:
where things are, the commands in order, the non-obvious traps, how to tell it is done.

- Change a skill after a correction, a costly mistake it would have prevented, or a change to the commands or files
  it names.
- Keep the `description` to one sentence that says when to use it; it is loaded in every session.
- Keep the body short. Link to `CLAUDE.md`, `docs/` and other skills instead of restating them; never copy a rule
  from `CLAUDE.md`.
- Give instructions, not history: cut any line that explains how a mistake once happened.
- Plain ASCII, lines of at most 130 columns, and nothing a public repository cannot hold.
- After a change, run every command the skill shows and check every path and link it names resolves.
