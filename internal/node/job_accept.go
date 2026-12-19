package node

import (
	"errors"
	"log"
	"net"
	"os"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/executor"
	"github.com/edgegrid/edgegrid/internal/job"
	"tailscale.com/client/tailscale/apitype"
)

// takes a job from a peer if allowed, runs it in the background, and saves the result for the sender to ask for
// the checks run in this order, and the first "no" is what the sender hears
//
//	alpha5-297b offers bravo...                       bravo answers
//	an old "job send hello", wire version 1          "job: unsupported version: peer sent 1, this node speaks 2"
//	not allowed in acl-jobs                           "this node is not accepting jobs from you"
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
func (a *Node) receiveJob(
	who *apitype.WhoIsResponse,
	hello discovery.Hello,
	conn net.Conn,
) error {
	// who the peer is comes from Tailscale, never from the ID in its hello
	var stableID, label string
	if who != nil && who.Node != nil {
		stableID = string(who.Node.StableID)
		label = who.Node.ComputedName
	}
	if label == "" {
		label = hello.NodeID
	}

	var claimed *job.Job // set once accept has claimed the slot and recorded the row
	accept := func(t *job.Job) error {
		if err := a.checkJobAccept(stableID, label); err != nil {
			return err
		}
		if err := a.checkJobSpace(label, t.Files); err != nil {
			return err
		}
		// with nowhere to save the result, the sender could never learn how it went, so refuse
		if a.history == nil {
			log.Printf("job: refused %s: no database to record the result", label)
			return errors.New("this node can't record results")
		}
		if !a.jobSlot.TryClaim() {
			log.Printf("job: refused %s: already running a job", label)
			return errors.New("this node is already running a job")
		}
		// saved before the verdict, so the row exists by the time the sender can ask
		if err := a.history.RecordJobStart(db.RoleReceived, t.ID, stableID, label, t.Kind); err != nil {
			a.jobSlot.Release()
			log.Printf("job: refused %s: %v", label, err)
			return errors.New("this node can't record results")
		}
		claimed = t
		return nil
	}

	log.Printf("job: inbound offer from %s", label)
	t, err := job.ProcessJob(conn, accept)
	if err != nil {
		// the verdict can fail after accept, so free the slot or it stays taken by a job that never runs
		if claimed != nil {
			a.jobSlot.Release()
			a.finishJob(claimed, db.JobFailed, nil, "verdict not delivered", nil)
		}
		return err
	}
	a.pruneOldResults()

	// the files come on this same connection, so this waits for them; the run itself goes in the background
	a.takeJob(conn, t, label)
	return nil
}

// runs an accepted job and saves how it ended, with any files it left for the sender
// the results folder is kept only for a done run that left files in it
//
//	train-mnist writes model.pt, prints "epoch 5 loss 0.03"   → done, output and [model.pt] saved, folder kept
//	hello prints "hello world", writes nothing                → done, no files, folder removed
//	fail exits 3 after writing half a model.pt                → failed, folder removed
//	node shuts down mid-run                                   → lost, folder removed
func (a *Node) runJob(t *job.Job, label string) {
	outDir, err := resultsDirFor(a.cfg.DataDir, t.ID)
	if err == nil {
		err = os.MkdirAll(outDir, 0o700)
	}
	if err != nil {
		log.Printf("job: %q (kind=%s) from %s: results folder: %v", t.ID, t.Kind, label, err)
		a.finishJob(t, db.JobFailed, nil, "this node could not make a results folder", nil)
		return
	}

	var out []byte
	var dir string
	if dir, err = jobDirFor(a.cfg.DataDir, t.ID); err == nil {
		out, err = executor.Run(a.runCtx, dir, t.Run, outDir)
	}
	if err != nil {
		os.RemoveAll(outDir)
		log.Printf("job: %q (kind=%s) from %s failed: %v", t.ID, t.Kind, label, err)
		status := db.JobFailed
		if a.runCtx.Err() != nil {
			status = db.JobLost
		}
		a.finishJob(t, status, nil, err.Error(), nil)
		return
	}

	files, err := listResultFiles(t.ID, outDir)
	if err != nil {
		os.RemoveAll(outDir)
		log.Printf("job: %q (kind=%s) from %s: %v", t.ID, t.Kind, label, err)
		a.finishJob(t, db.JobFailed, nil, "could not read the result files: "+err.Error(), nil)
		return
	}
	if len(files) == 0 {
		os.RemoveAll(outDir)
	}
	log.Printf("job: %q (kind=%s) from %s finished: %q, %d file(s)", t.ID, t.Kind, label, out, len(files))
	a.finishJob(t, db.JobDone, out, "", files)
}

// saves how a job ended
// if this fails the row shows running until the next restart marks it lost, so it is logged
func (a *Node) finishJob(t *job.Job, status db.JobStatus, out []byte, errMsg string, files []db.JobFile) {
	if err := a.history.RecordJobFinish(db.RoleReceived, t.ID, status, out, errMsg, files); err != nil {
		log.Printf("job: %q: could not store its result, dispatcher will see it running: %v", t.ID, err)
	}
}
