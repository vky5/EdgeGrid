package job

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"

	"github.com/edgegrid/edgegrid/internal/acl"
	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/node"
)

// refuses a job from a peer the job ACL doesn't allow, with "this node is not accepting jobs from you"
// acl-jobs/nK7xQ2CNTRL says allow=true                         → nil
// acl/nK7xQ2CNTRL says allow=true, acl-jobs has no file        → refused; file trust doesn't count
// no file, acl-jobs.default says "allow"                       → nil
// no file, acl-jobs.default missing                            → refused
// acl-jobs/nK7xQ2CNTRL can't be read                           → refused
func (r *Runner) checkJobAccept(stableID, label string) error {
	dataDir := r.node.DataDir()

	allowed, err := acl.Jobs.Allows(dataDir, stableID)
	if err != nil {
		log.Printf("job: refusing job from %s: acl lookup for %q: %v", label, stableID, err)
	}
	if !allowed {
		log.Printf("job: refused job from %s (%s) — a job runs their code here; to allow it, create %s with allow=true",
			label, stableID, acl.Jobs.File(dataDir, stableID))
		return errors.New("this node is not accepting jobs from you")
	}
	return nil
}

// takes a job from a peer if allowed, runs it in the background, and saves the result for the sender to ask for
// the checks run in this order, and the first "no" is what the sender hears
//
//	alpha5-297b offers bravo...                       bravo answers
//	an old "job send hello", wire version 1          "job: unsupported version: peer sent 1, this node speaks 2"
//	not allowed in acl-jobs                           "this node is not accepting jobs from you"
//	asks for an env kind this node doesn't have       "this edgegrid can't set up \"rust\" environments"
//	asks for a bad version of a known kind            "python env: \"3\" is not a version like 3.12 or 3.12.8"
//	too big for this disk                             "not enough free space: need 308.5 MiB (files 52.5 MiB plus 256.0 MiB spare), have 200.0 MiB"
//	no database open                                  "this node can't record results"
//	another job still running                         "this node is already running a job"
//	all fine                                          yes; a "received" row is saved as running, then this node asks for its files, see takeJob
//
//	how the run then ends up in the row
//	python train.py prints "epoch 1 loss 0.21"        done, output "epoch 1 loss 0.21\n"
//	sh train.sh exits 3                               failed, "[sh train.sh]: exit status 3 (stderr: \"boom\\n\")"
//	still running when the node shuts down            lost, "[sleep 30]: signal: killed (stderr: \"\")"
//	sender hangs up before hearing yes                failed, "verdict not delivered", and nothing runs
func (r *Runner) receiveJob(from node.From, conn net.Conn) error {
	stableID, label := from.StableID, from.Name

	var claimed *wire.Job // set once accept has claimed the slot and recorded the row
	accept := func(t *wire.Job) error {
		if err := r.checkJobAccept(stableID, label); err != nil {
			return err
		}
		if err := CheckEnv(t.Env); err != nil {
			log.Printf("job: refused %s: %v", label, err)
			return err
		}
		if err := r.checkJobSpace(label, t.Files); err != nil {
			return err
		}
		// with nowhere to save the result, the sender could never learn how it went, so refuse
		if r.node.DB() == nil {
			log.Printf("job: refused %s: no database to record the result", label)
			return errors.New("this node can't record results")
		}
		if !r.jobSlot.TryClaim() {
			log.Printf("job: refused %s: already running a job", label)
			return errors.New("this node is already running a job")
		}
		// saved before the verdict, so the row exists by the time the sender can ask
		if err := r.node.DB().RecordJobStart(db.RoleReceived, t.ID, stableID, label, t.Kind); err != nil {
			r.jobSlot.Release()
			log.Printf("job: refused %s: %v", label, err)
			return errors.New("this node can't record results")
		}
		claimed = t
		return nil
	}

	log.Printf("job: inbound offer from %s", label)
	t, err := wire.ProcessJob(conn, accept)
	if err != nil {
		// the verdict can fail after accept, so free the slot or it stays taken by a job that never runs
		if claimed != nil {
			r.jobSlot.Release()
			r.finishJob(claimed, db.JobFailed, nil, "verdict not delivered", nil)
		}
		return err
	}
	r.pruneOldResults()

	// the files come on this same connection, so this waits for them; the run itself goes in the background
	r.takeJob(conn, t, label)
	return nil
}

// offers a job to each peer in turn, then sends the wanted files from dir to the first that says yes
// it tries every peer it is given, online or not; callers drop offline ones first
// a broken upload isn't tried on the next peer; the job is recorded here as failed, since the peer has already dropped it
//
//	alpha5-a720 says busy, bravo says yes, all 7 files sent  → bravo, nil; a "sent" row is saved for bravo
//	bravo says yes, link drops during train-images           → bravo, "upload to bravo broke: …"; the sent row says failed
//	train.py was saved again after it was listed             → bravo, "upload to bravo broke: train.py changed after it was listed; send again"
//	both say no → discovery.Peer{}, and an error of one line per peer:
//		alpha5-a720: peer refused the transfer: this node is already running a job
//		bravo: peer refused the transfer: this node is not accepting jobs from you
//		no peer accepted the job
func (r *Runner) Dispatch(ctx context.Context, peers []discovery.Peer, t *wire.Job, dir string) (discovery.Peer, error) {
	if err := t.Validate(); err != nil {
		return discovery.Peer{}, err
	}
	var errs []error

	for _, peer := range peers {
		conn, err := r.node.Open(ctx, peer, discovery.IntentJob)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", peer.Hostname, err))
			continue
		}

		if err := wire.Offer(conn, t); err != nil {
			conn.Close()
			errs = append(errs, fmt.Errorf("%s: %w", peer.Hostname, err))
			continue
		}

		r.recordSentJob(t, peer)
		if err := r.sendJobFiles(conn, t, dir, peer.Hostname); err != nil {
			conn.Close()
			r.recordSentFailed(t, "upload broke: "+err.Error())
			return peer, fmt.Errorf("upload to %s broke: %w", peer.Hostname, err)
		}
		conn.Close()
		return peer, nil // this peer accepted — dispatch is done
	}

	errs = append(errs, errors.New("no peer accepted the job"))
	return discovery.Peer{}, errors.Join(errs...)
}

// saves that the job was sent, so its result can be matched to it later
// without a database the job still runs, it just isn't tracked here
func (r *Runner) recordSentJob(t *wire.Job, peer discovery.Peer) {
	if r.node.DB() == nil {
		return
	}
	if err := r.node.DB().RecordJobStart(db.RoleSent, t.ID, peer.ID, peer.Hostname, t.Kind); err != nil {
		log.Printf("job: could not record dispatch of %q: %v", t.ID, err)
	}
}

// marks a sent job failed here without asking the peer, e.g. when its files never got there
func (r *Runner) recordSentFailed(t *wire.Job, errMsg string) {
	if r.node.DB() == nil {
		return
	}
	if err := r.node.DB().RecordJobFinish(db.RoleSent, t.ID, db.JobFailed, nil, errMsg, nil); err != nil {
		log.Printf("job: could not record failed upload of %q: %v", t.ID, err)
	}
}
