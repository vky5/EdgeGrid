package job

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// how this node goes back and asks about jobs it sent
// runs inside `up` and the dashboard, never inside `job send`
//
//	once at startup, then every checkEvery (1 minute)
//	┌──────────────────────────────────────┐
//	│ feeder, 1 goroutine (feedDueJobs)    │
//	│                                      │
//	│ 1. which sent jobs are due?  ────────┼──► jobs table (DueSentJobs)
//	│ 2. who is on the network right now? ─┼──► Tailscale (currentPeers)
//	│    no answer: skip this round        │
//	│ 3. claim each due job        ────────┼──► jobs table (ClaimSentJob):
//	│    claim failed: skip it             │    attempts + 1,
//	│                                      │    next check = now + checkWait
//	│ 4. put it on the channel             │
//	└──────────────────┬───────────────────┘
//	                   │
//	                   ▼
//	      ══════════ checks channel ══════════   feeder waits here while
//	        │      │      │      │      │      every worker is busy
//	        ▼      ▼      ▼      ▼      ▼
//	      ┌────┐ ┌────┐ ┌────┐ ┌────┐ ┌────┐
//	      │ w1 │ │ w2 │ │ w3 │ │ w4 │ │ w5 │   JOB_CHECK_WORKERS, default 5
//	      └─┬──┘ └────┘ └────┘ └────┘ └────┘
//	        │
//	        │  each worker, one job at a time (checkSentJob):
//	        │
//	        │  other node offline or gone?   don't dial
//	        │  otherwise ask it ───────────────────────────►  other node
//	        │                  ◄───────────────────────────  answer
//	        │
//	        │  running               → leave it, next check is already set
//	        │  done / failed / lost  → save it on the row, finished
//	        │  no answer, < 7 days   → leave it
//	        │  no answer, ≥ 7 days   → lost: "no answer from <host>"
//	        ▼

// how often feeder checks in the db for the job
const checkEvery = time.Minute

// most due jobs the feeder reads from the table in one look
// e.g. 250 overdue after a week off: 100 now, 100 next minute, 50 after that
const maxDuePerRound = 100

// package feeder gives to a worker
type dueCheck struct {
	rec   db.JobRecord              // the job we are checking
	peers map[string]discovery.Peer // who was online when feeder ran
}

// gets who is on the network right now, keyed by Tailscale ID
// e.g. bravo's ID → bravo, online
type peersFunc func(ctx context.Context) (map[string]discovery.Peer, error)

// starts the feeder and workers, if this node keeps a job history
// called from Start, so `up` and the dashboard run it and `job send` doesn't
func (r *Runner) startJobChecks(ctx context.Context) {
	if r.node.DB() == nil {
		return
	}
	r.runJobChecks(ctx, r.workers, checkEvery, r.askResult, r.currentPeers, time.Now)
}

// starts one feeder and the workers, joined by the checks channel
// e.g. 5 workers, and a feeder that looks now and then every minute
func (r *Runner) runJobChecks(startCtx context.Context, workers int, interval time.Duration, ask askFunc, peers peersFunc, now func() time.Time) {
	// stops on Ctrl+C or when the node closes, whichever comes first
	ctx, cancel := context.WithCancel(r.runCtx)
	stop := context.AfterFunc(startCtx, cancel)

	// no room inside, so each send waits for a free worker
	// and the channel hands each job to exactly one worker
	checks := make(chan dueCheck)

	// the workers, e.g. 5: each takes a job off the channel, checks it, takes the next
	// they stop when the feeder closes the channel
	for range workers {
		r.runs.Go(func() {
			for c := range checks {
				r.checkSentJob(ctx, ask, c.rec, c.peers, now())
			}
		})
	}

	// the feeder, just one: looks for due jobs now, then every interval, until shutdown
	// counted on r.runs like the workers, so Close waits for both before closing the db
	r.runs.Go(func() {
		defer stop()
		defer cancel()
		defer close(checks) // tells the workers there is nothing more coming

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			r.feedDueJobs(ctx, checks, peers, now())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

// claims each due job, then hands it to a free worker
// e.g. 12 due: hands out 5, then the next one each time a worker frees up
func (r *Runner) feedDueJobs(ctx context.Context, checks chan<- dueCheck, peers peersFunc, now time.Time) {
	due, err := r.node.DB().DueSentJobs(now, maxDuePerRound)
	if err != nil {
		log.Printf("job: list jobs due a check: %v", err)
		return
	}
	if len(due) == 0 {
		return
	}
	// no peer list means every node looks offline,
	// so skip the round rather than give up on week-old jobs
	online, err := peers(ctx)
	if err != nil {
		log.Printf("job: skipping this round of checks, no peer list: %v", err)
		return
	}
	for _, rec := range due {
		claimed, err := r.node.DB().ClaimSentJob(rec.JobID, now, now.Add(checkWait(rec.Attempts+1)))
		if err != nil {
			log.Printf("job: %q: claim for a check: %v", rec.JobID, err)
			continue
		}
		if !claimed {
			continue // already done, or another process on this profile took it
		}
		rec.Attempts++
		select {
		case checks <- dueCheck{rec: rec, peers: online}:
		case <-ctx.Done():
			return
		}
	}
}

// the real peersFunc: every edgegrid device Tailscale knows right now, online or not
func (r *Runner) currentPeers(ctx context.Context) (map[string]discovery.Peer, error) {
	lc, err := r.node.LocalClient()
	if err != nil {
		return nil, err
	}
	list, err := discovery.Snapshot(ctx, lc)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]discovery.Peer, len(list))
	for _, p := range list {
		byID[p.ID] = p
	}
	return byID, nil
}

// the longest gap between two checks on a sent job, a day
const maxCheckWait = 24 * time.Hour

// how long to wait before the next check, from how many checks came before
// 10 minutes, doubled each time, at most a day
//
//	attempts   wait          time since sent
//	0          10 min        10 min
//	1          20 min        30 min
//	2          40 min        1 h 10 min
//	7          21 h 20 min   1 day 18 h 30 min
//	8 or more  1 day         then once a day
func checkWait(attempts int) time.Duration {
	wait := db.FirstCheckAfter // time between sending a job and first time feeder checks on it
	for i := 0; i < attempts; i++ {
		wait *= 2
		if wait >= maxCheckWait {
			return maxCheckWait
		}
	}
	return wait
}

// whether a sent job is too old to keep asking about
// the node that ran it keeps results 7 days, so asking after that can't help
// e.g. sent 2026-11-14 09:00: false until 2026-11-21 09:00, true from then on
func shouldGiveUp(startedAt, now time.Time) bool {
	return now.Sub(startedAt) >= wire.ResultRetention
}

// asks the other computer how one job went; r.askResult in real use, a fake in tests
//
//	ask(ctx, alpha5-297b, "fba47d80-…") → {Status: "done", Output: "hello from B\n"}, nil
//	ask(ctx, alpha5-297b, "fba47d80-…") → {Status: "running"}, nil
//	ask(ctx, alpha5-297b, "fba47d80-…") → {Status: "lost", Error: "no record of this job"}, nil
//	ask(ctx, alpha5-297b, "fba47d80-…") → {}, "context deadline exceeded"   (B didn't answer)
type askFunc func(ctx context.Context, peer discovery.Peer, jobID string) (wire.ResultResponse, error)

// asks the node that ran a sent job how it went, and saves the answer once the job is over
// peers is who is on the network right now, by Tailscale ID, e.g.
//
//	peers := map[string]discovery.Peer{
//		"nK7xQ2CNTRL": {
//			ID:       "nK7xQ2CNTRL",
//			Hostname: "alpha5-297b",
//			IP:       netip.MustParseAddr("100.x.y.z"),
//			Online:   true, // dialled
//		},
//		"nP3mR8CNTRL": {
//			ID:       "nP3mR8CNTRL",
//			Hostname: "old-laptop",
//			IP:       netip.MustParseAddr("100.x.y.z"),
//			Online:   false, // known to Tailscale but switched off: skipped, unless the job is 7 days old
//			LastSeen: time.Date(2026, 11, 19, 22, 4, 0, 0, time.Local),
//		},
//	}
//
// what happens to the row, for a job sent to alpha5-297b:
//
//	answer                          row afterwards
//	running                         left alone, however old the job is
//	done, "hello from B"            done, output saved
//	failed or lost, with a reason   the same status and reason
//	no answer, sent 2 days ago      left for its next check
//	no answer, sent 8 days ago      lost, "no answer from alpha5-297b"
//	this node shutting down         left alone
func (r *Runner) checkSentJob(ctx context.Context, ask askFunc, rec db.JobRecord, peers map[string]discovery.Peer, now time.Time) {
	peer, found := peers[rec.PeerID]
	tooOld := shouldGiveUp(rec.StartedAt, now)

	// an offline peer is still dialled once before giving up on its job
	// so Tailscale being a minute late to say it's back can't lose a finished result
	if found && (peer.Online || tooOld) {
		resp, err := ask(ctx, peer, rec.JobID)
		switch {
		case err == nil && resp.Status == wire.StatusRunning:
			return // still working, the next check is already set
		case err == nil:
			log.Printf("job: %q: %s answered %s on check %d", rec.JobID, rec.PeerHostname, resp.Status, rec.Attempts)
			r.recordSentResult(rec.JobID, resp)
			return
		case ctx.Err() != nil:
			return // this node is shutting down, which says nothing about the other one
		}
		log.Printf("job: %q: could not reach %s on check %d: %v", rec.JobID, rec.PeerHostname, rec.Attempts, err)
	}

	if !tooOld {
		return
	}
	log.Printf("job: %q: giving up, no answer from %s since %s", rec.JobID, rec.PeerHostname, rec.StartedAt.Format(time.DateTime))
	r.recordSentResult(rec.JobID, wire.ResultResponse{
		Status: wire.StatusLost,
		Error:  fmt.Sprintf("no answer from %s", rec.PeerHostname),
	})
}
