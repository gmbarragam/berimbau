---
harness: pi
model: local/qwen3-coder-30b:high
tools: Read,Edit,Write,Grep,Glob,LS,Bash
allow: Read, Edit, Write, Grep, Glob, LS, Bash(git log, -n *), Bash(sleep *)
deny: WebFetch, LS, Bash(rm *)
scribe: local/qwen3-4b
writes_card: true
max_budget_usd: 1.25
---
Plan the card. Write the task.
