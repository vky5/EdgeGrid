// Package job runs jobs between nodes: sending one with its files, taking one from a peer and running it,
// and fetching how it went with the files it left. The bytes on the connection are in job/wire.
package job

import (
	"context"
	"net"
	"sync"

	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/node"
)

// the job feature of one node, both sides: what it sent and what it runs for others
type Runner struct {
	node    *node.Node
	workers int // how many sent jobs are checked on at once, e.g. 5; read by Start

	jobSlot slot
	stage   jobStage // what the running job is doing, for the sender's result asks
	// job IDs whose result files are downloading right now, so two goroutines never fetch the same job
	// the two ways that can happen are written out on fetchResultFiles
	fetching sync.Map

	runCtx   context.Context // cancelled by Close, which kills any running job
	stopRuns context.CancelFunc
	runs     sync.WaitGroup // Close waits on this so no job outlives the runner
}

// sets up jobs on n and starts taking jobs and result asks from peers; call before n.Start
// workers is how many sent jobs Start checks on at once, e.g. cfg.JobCheckWorkers
func New(n *node.Node, workers int) *Runner {
	r := &Runner{node: n, workers: workers}
	r.runCtx, r.stopRuns = context.WithCancel(context.Background())
	n.Handle(discovery.IntentJob, func(from node.From, conn net.Conn) { _ = r.receiveJob(from, conn) })
	n.Handle(discovery.IntentResult, r.receiveResult)
	return r
}

// goes back now and then to ask about jobs this node sent, until ctx ends; `up` and the dashboard call it, `job send` doesn't
func (r *Runner) Start(ctx context.Context) {
	r.startJobChecks(ctx)
}

// kills any running job and waits for it to finish saving; call it before the node's Close, which shuts the database
func (r *Runner) Close() {
	r.stopRuns()
	r.runs.Wait()
}

// whether this node is running a job right now
// kept only in memory, since no job survives a restart
type slot struct {
	mu   sync.Mutex
	busy bool
}

// marks the slot busy if it's free; false means another job got it first
// e.g. a second offer is then refused with "this node is already running a job"
func (ts *slot) TryClaim() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	if ts.busy {
		return false
	}
	ts.busy = true
	return true
}

// frees the slot for the next job
func (ts *slot) Release() {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.busy = false
}
