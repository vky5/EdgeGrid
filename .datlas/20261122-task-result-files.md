---
id: 20261122-task-result-files
title: A task hands its files back to the sender, which picks the ones it wants
level: story
system: tasks
status: accepted
date: 2026-11-22 21:27
tags: []
realizes: []
supersedes: []
---
## Decision
A run saves files into a folder it is given. The answer to "how did it go" lists them, the sender picks the ones it wants, and each comes over the same connection, checked by hash.

## Example
1. Node A sends `train-mnist` to node B. The script saves `model.pt` and `metrics.json` into its folder.
2. A asks how it went. B answers done, listing both files with size and hash.
3. A wants both. B sends one, then the other.
4. A checks each against the list and saves it.
5. Only then is the task done on A. A broken download leaves it running, asked again later.

## Why
- The sender may be asleep when training ends, so it fetches when back.
- Messages stay small; big files stream to disk in checked pieces.

## Alternatives rejected
- **B pushes the files**: fails while A is off; A's file allow list could refuse them.
- **Inline under 64 KB, file above**: two ways to do one thing.
- **Raise the 64 KB cap**: whole message in memory.

## Diagram
```flowreel
title: A task hands files back
theme: light
hold: 2s
size: [960, 360]
blocks:
  adisk: {label: "A's folder", shape: circle, at: [0.08, 0.42]}
  a: {label: "Node A", at: [0.3, 0.42]}
  b: {label: "Node B", colour: blue, at: [0.7, 0.42]}
  bdisk: {label: "B's folder", shape: circle, at: [0.92, 0.42]}
arrows:
  - a <-> b
  - a -- adisk dashed
  - b -- bdisk dashed
steps:
  - [a -> b 2s "how did a7d4 go", say "A sent task a7d4 to B earlier and now asks how it went" 2.8s]
  - [pulse b 1.2s, say "B looks up the task and the files the run left" 2.4s]
  - b -> a 2s green "done, 5 files"
  - [a -> b 2s amber "want 2 of them", say "A picks model.pt and metrics.json" 2.4s]
  - b -> a 1.2s "model.pt, 10 MB"
  - [a -> b 1s green "matches so send", say "A checks the size and hash against B's list" 2.4s]
  - [set a -> b flow, say "chunks arrive and each one is checked" 2.4s]
  - repeat 3 [b -> a 0.8s blue "chunk"]
  - set a -> b noflow
  - [a -> adisk 2s green "model.pt", say "the whole file is checked and then saved" 2.4s]
  - say "metrics.json comes the same way and then A marks the task done" 2.8s
  - set a green
```
