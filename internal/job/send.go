package job

import (
	"context"
	"errors"
	"fmt"

	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// no peer was online to offer the job to
var ErrNoOnlinePeers = errors.New("no online peers to dispatch to")

// builds a job from a folder: every file in it, the command to run, and the env or nil
// kind is the job's name in history, e.g. the folder name "mnist-job"
//
//	"./mnist-job", "mnist-job", [python train.py], python 3.12   → a job with its 6 files
//	"./mnist-job", …, python "3"                                 → `python env: "3" is not a version like 3.12 or 3.12.8`
//	"./missing", …                                               → "reading ./missing: …"
func NewFolderJob(dir, kind string, run []string, env *wire.Env) (*wire.Job, error) {
	files, err := wire.ListFiles(dir)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	t, err := wire.New(kind, run)
	if err != nil {
		return nil, fmt.Errorf("building job: %w", err)
	}
	t.Files = files
	t.Env = env
	if err := CheckEnv(t.Env); err != nil {
		return nil, err
	}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return t, nil
}

// what Send tells its caller along the way, so `job send` can print it and the dashboard can show it
// any of them may be nil
type SendSteps struct {
	Dispatching func(t *wire.Job, peers int)   // about to offer the job, e.g. to 2 online peers
	Accepted    func(peer discovery.Peer)      // a peer took it and has all its files
	Running     func(resp wire.ResultResponse) // each "still running" answer, with its stage
}

// offers a job to the online peers until one takes it, then waits for its result
// the one path `job send` and the dashboard's Jobs tab both use, so a later change to how jobs travel is made once
//
//	bravo takes it and finishes      → bravo, its done/failed/lost answer, nil
//	nobody online                    → ErrNoOnlinePeers
//	everyone refuses                 → "dispatch failed: bravo: … \n no peer accepted the job"
//	bravo silent for 10 min          → bravo, "gave up waiting for the job result (…): job 3f2b… may still be running on bravo"
//	ctx cancelled while waiting      → bravo, "stopped waiting: job 3f2b… may still be running on bravo"
func (r *Runner) Send(ctx context.Context, t *wire.Job, dir string, steps SendSteps) (discovery.Peer, wire.ResultResponse, error) {
	lc, err := r.node.LocalClient()
	if err != nil {
		return discovery.Peer{}, wire.ResultResponse{}, fmt.Errorf("local client: %w", err)
	}
	peers, err := discovery.Snapshot(ctx, lc)
	if err != nil {
		return discovery.Peer{}, wire.ResultResponse{}, fmt.Errorf("peer snapshot: %w", err)
	}
	var online []discovery.Peer
	for _, p := range peers {
		if p.Online {
			online = append(online, p)
		}
	}
	if len(online) == 0 {
		return discovery.Peer{}, wire.ResultResponse{}, ErrNoOnlinePeers
	}

	if steps.Dispatching != nil {
		steps.Dispatching(t, len(online))
	}
	peer, err := r.Dispatch(ctx, online, t, dir)
	if err != nil {
		return peer, wire.ResultResponse{}, fmt.Errorf("dispatch failed: %w", err)
	}
	if steps.Accepted != nil {
		steps.Accepted(peer)
	}

	resp, err := r.AwaitResult(ctx, peer, t.ID, steps.Running)
	if err != nil {
		if ctx.Err() != nil {
			err = errors.New("stopped waiting")
		}
		return peer, resp, fmt.Errorf("%w: job %s may still be running on %s", err, t.ID, peer.Hostname)
	}
	return peer, resp, nil
}
