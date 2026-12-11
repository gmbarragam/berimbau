---
harness: claude
model: claude-sonnet-5
tools: Read,Edit,Bash
allow: Read, Edit, Bash(git log, -n *), Bash(sleep *)
deny: WebFetch, Bash(rm *)
plugins: lint
scribe: off
writes_card: true
max_budget_usd: 1.25
---
Plan the card. Write the task.
