---
id: 20261122-task-check-feeder-workers
title: One feeder claims due sent tasks and hands them to a pool of workers over a channel
level: detail
system: tasks
status: accepted
date: 2026-11-22 00:56
tags: []
realizes: [20261122-task-sender-collects-results]
supersedes: []
---
## Decision
`Start` (node/node.go) launches one feeder and `TASK_CHECK_WORKERS` workers, default 5, joined by an unbuffered channel (node/task_checks.go). The feeder claims each due task before handing it over.

## Example
1. At startup, then every minute (`checkEvery`), the feeder calls `DueSentTasks(now, 100)` (db/tasks.go). Nothing due: no further work.
2. 12 tasks are due. It calls `currentPeers` once, Tailscale's device list by ID. If that fails, it skips the round.
3. For each task, `ClaimSentTask` adds one attempt and moves the next check to now plus `checkWait`. A failed claim means it is done or another process took it.
4. It sends the task on the channel. 5 go out; the 6th waits until a worker frees up.
5. Each worker runs `checkSentTask` (node/task_recover.go) and takes the next.
6. On shutdown the feeder exits and closes the channel, the workers stop, and `Close` waits for all 6 on `a.runs` before closing the database.

## Why
- The claim stops the next minute's look from handing out a task still queued or being asked.
- Two processes on one profile can't both claim the same check.
- The channel holds nothing, so a crash never leaves claimed tasks unasked.

## Alternatives rejected
- **A list in memory of handed-out tasks**: two processes on one profile would both ask.
- **Batches of 5**: one dead peer holds up the other four.

## Diagram
```flowreel
title: "Node A checks on tasks it sent earlier"
theme: light
hold: 2s
size: [960, 540]
blocks:
  db: {label: "Tasks table", shape: circle, at: [0.1, 0.2]}
  feeder: {label: "Feeder", at: [0.1, 0.72]}
  jobs: {label: "Jobs channel", shape: pill, at: [0.35, 0.72]}
  w1: {label: "Worker 1", at: [0.6, 0.14]}
  w2: {label: "Worker 2", at: [0.6, 0.45]}
  w3: {label: "Worker 3", at: [0.6, 0.78]}
  p1: {label: "Peer 1", colour: blue, at: [0.88, 0.3]}
  p2: {label: "Peer 2 (off)", colour: grey, at: [0.88, 0.78]}
arrows:
  - feeder <-> db "due tasks"
  - feeder -> jobs
  - jobs -> w1
  - jobs -> w2
  - jobs -> w3
  - w1 <-> p1
  - w2 <-> p1
  - w3 -- p2 dashed "offline"
steps:
  - say "every minute the feeder asks the tasks table which sent tasks are due" 2.8s
  - feeder -> db 1.2s "which are due"
  - db -> feeder 1.2s "3 are due"
  - [feeder -> db 1s amber "claim all 3", say "claiming moves each task's next check later so no one picks it twice" 3.2s]
  - feeder -> jobs 1s "3 jobs"
  - [jobs -> w1 1s "slow", jobs -> w2 1s "train", jobs -> w3 1s "backup", say "each worker takes one job" 2.4s]
  - [w1 -> p1 2s "slow?", w2 -> p1 2s "train?", set w3 grey, say "Peer 1 ran slow and train. Peer 2 ran backup but is off so Worker 3 skips it" 3.2s]
  - [p1 -> w1 2s green "done", p1 -> w2 2s amber "running"]
  - [w1 -> db 2s green "slow done", set w2 amber, say "slow is saved as done and train keeps waiting" 2.8s]
  - say "train and backup are asked again at their next check" 2.8s
```
