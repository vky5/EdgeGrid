---
id: 20261122-task-fetch-once
title: Only one goroutine on the sender downloads a task's files at a time
level: detail
system: tasks
status: accepted
date: 2026-11-22 22:57
tags: []
realizes: [20261122-task-result-files]
supersedes: []
---
## Decision
Before downloading a done task's files, the sender claims the task ID in an in-memory set (`a.fetching`, node/task_results.go). Anyone else asking about that task meanwhile backs off and tries later.

## Example
1. 09:09:50, the live wait asks Peer 1 about task a7d4: done, with a 2 GB `model.pt`. It claims a7d4 and starts a 10 minute download.
2. 09:10, the background check for a7d4 is due. Peer 1 also says done.
3. The worker tries to claim a7d4, finds it taken, and gets "already being fetched". The row stays running.
4. The live wait finishes and releases a7d4. The next check finds `model.pt` already saved with the right hash and downloads nothing.

## Why
- Asks don't overlap, but a download already running does: past the live wait's 10 minutes, or past a claim's next check.
- One EdgeGrid per profile (the profile lock), so memory is enough.

## Alternatives rejected
- **Separate live and background download paths**: both overlaps happen during a download, so splitting removes neither.

## Diagram
```flowreel
title: "Only one download per task"
theme: light
hold: 2s
size: [960, 520]
blocks:
  guard: {label: "Fetching set", shape: pill, colour: purple, at: [0.14, 0.48]}
  live: {label: "Live wait", at: [0.48, 0.15]}
  worker: {label: "Background check", at: [0.48, 0.82]}
  b: {label: "Peer 1", colour: blue, at: [0.88, 0.48]}
arrows:
  - live <-> b
  - worker <-> b
  - live <-> guard
  - worker <-> guard
steps:
  - [live -> b 2s "how did a7d4 go", say "09:09 the live wait in task send asks Peer 1" 2.8s]
  - b -> live 2s green "done, 2 GB"
  - live -> guard 1s "claim a7d4"
  - [guard -> live 1s green "yours", set guard "Fetching a7d4"]
  - set live -> b flow
  - b -> live 16s blue "model.pt" &
  - say "the download takes about 10 minutes" 2.4s
  - [worker -> b 2s "how did a7d4 go", say "09:10 the background check for a7d4 is due" 2.8s]
  - b -> worker 2s green "done"
  - worker -> guard 1s "claim a7d4"
  - [guard -> worker 1.2s red "taken", say "already being fetched so it tries again later" 2.8s]
  - pause 6s
  - set live -> b noflow
  - [live -> guard 1s "release", set guard "Fetching set"]
  - say "the next check finds the file already saved" 3.2s
```
