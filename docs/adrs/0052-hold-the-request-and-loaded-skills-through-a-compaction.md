# 0052. Hold the request and loaded skills through a compaction

- **Status:** Accepted
- **Date:** 2026-12-27
- **Source:** Humagen's server loads skills into the agent that asked, in place
  of a second agent that ran one.

## Context

A compaction keeps the system prompt, the first user message and the last few
turns, and replaces the rest with a summary. Two things a turn must go on
following were in the rest:

- **A loaded skill.** `load_skill` returns instructions as a tool result
  ([0028](0028-skills-supply-content-and-never-grant-permission.md)). A few
  tool calls later the result is old enough to be summarized, and the model
  goes on without the rules it loaded.
- **The turn's own request.** The first user message is the request only in a
  turn with no history. A turn that replays a thread, or is given repository
  guidance, has its request further down. A skill named in the request went
  with it.

## Decision

**What a model has to follow is never summarized.** `summary` and
`relevant_plus_summary` hold two kinds of message word for word, after the
summary:

- The result of a tool that `CompactConfig.ExcludeTools` names, with the call
  it answers. The field already meant this for `clear_tool_results`.
- With `CompactConfig.KeepRequest`, the latest user message.

A turn run by `orchestration/turn/native` sets both, with `load_skill` as the
tool. Nothing about a loaded skill is kept outside the history, so a parked
turn, a retry and another process see the same skills.

**A repository's skills are offered through `load_skill`.** The offer named
`use_skill`, a tool of the server's. The loader now has one name everywhere.

## Consequences

- A long turn follows the skill it loaded to the end.
- What is held is sent on every later call of the turn. A host bounds the size
  of the skills it serves.
- The other calls made beside a held one are kept too, since a call and its
  results are never parted.
- When all of the older messages are held, no summary is written, and the turn
  goes on as it is.
- A host whose loader is called `use_skill` must rename it to `load_skill` to
  be offered a repository's skills.

## Alternatives

- **Put the skill in the system prompt.** It would survive, but as system
  content, which 0028 rules out, and it would end the prompt cache at the top.
- **Load it again after a compaction.** It asks the model to notice what it
  has forgotten.
- **Keep loaded skills in the toolset and add them back.** `skills.Toolset`
  keeps its state in the process, so a restart or another replica would not
  have them.
