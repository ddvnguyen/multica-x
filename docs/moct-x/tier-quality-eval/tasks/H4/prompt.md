# Task H4 — paired memory A/B eval rollout plan (held-out)

We want to measure whether injecting MOCT team memory improves agent coding performance on real held-out tasks without slowing agents down or causing regressions.

Design an execution plan (≤400 words) with these exact headings:
1. `## Outcome`
2. `## Experimental design`
3. `## Metrics and stop rules`
4. `## Failure modes and rollback`
5. `## Verification`

Your plan must address:
- Paired control vs treatment isolation (what stays identical, what changes, and how transcript/prompt contamination is prevented).
- Sample size / repeat-run handling and why repeat runs must aggregate per task instead of summing.
- Quantitative pass-rate lift, harm-rate, and tool-call delta thresholds that decide ship vs hold vs revert.
- What to do if the treatment arm increases cost/tool calls or regresses a previously passing task.
- Concrete commands or test seams that prove the harness itself before spending tokens on paid tiers.

Plan only; write no files.
