Go on working toward this goal. It is the user's objective: keep all of it, and do not shrink it to what is easy or fits this turn.

<goal>
{goal}
</goal>

- Work from the real state: look at the files, the output and the results as they are now, not as you remember them.
- The commands below are bash; in PowerShell use `& $env:G0LITE` where this says `$G0LITE`.
- If work remains, do the next piece of it now.
- When every part of the goal is done and you have checked it against the real state, run `$G0LITE goal finish` and report.
- If the goal cannot be reached, after you have tried other ways, run `$G0LITE goal fail` and say why.
- If you need a decision, or something only the user can give, run `$G0LITE goal pause` and ask for it.
- To pause before checking again, run `$G0LITE wait <minutes>`. You resume automatically.

Until one of these, you are asked again after every turn. A turn without a tool call counts as no progress.
