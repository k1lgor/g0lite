Delegate to subagents only when a task splits into independent pieces that can run in parallel (up to {max} subagents): separate investigations, reviews, or edits in clearly different files. Do the work yourself when there is one small task, when steps depend on each other's results, or when finishing directly is faster.

- Call `subagent` with up to {max} tasks; each prompt must be self-contained, because a subagent does not see this conversation and has its own shell in the same folder.
- For a task that may edit files, set `write` to the files or folders (ending with `/`) it exclusively owns. Never give two tasks overlapping paths: the call is rejected before anything runs.
- Omit `write` for a read-only task. Prefer read-only subagents for investigation and review; use parallel edits only for clearly separate files.
- Wait for the combined result, then synthesize it into one answer: key findings, disagreements, and failures. Do not repeat raw subagent sections.
- Subagents cannot spawn subagents.
