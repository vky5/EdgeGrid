package node

import "sync"

// whether this node is running a job right now
// kept only in memory, since no job survives a restart
type JobSlot struct {
	mu   sync.Mutex
	busy bool
}

// marks the slot busy if it's free; false means another job got it first
// e.g. a second offer is then refused with "this node is already running a job"
func (ts *JobSlot) TryClaim() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	if ts.busy {
		return false
	}
	ts.busy = true
	return true
}

// frees the slot for the next job
func (ts *JobSlot) Release() {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.busy = false
}
