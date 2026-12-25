package job

import (
	"errors"
	"log"
	"net"
	"time"

	"github.com/edgegrid/edgegrid/internal/blob"
	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/node"
)

// how long the ask and the answer may take, 10s; both messages are small
// sending files after that gets more time, see resultFilesTimeout
const resultTimeout = 10 * time.Second

// the longest sending a job's files may take, 30 minutes, the same cap as any file transfer
// within that, a transfer that stops moving for 60s is dropped
const resultFilesTimeout = blob.MaxTransferTime

// answers a peer asking how a job it sent us went, then sends the files it asks for
// who is asking comes from Tailscale, and only the node that sent the job gets an answer
func (r *Runner) receiveResult(from node.From, conn net.Conn) {
	requester := from.StableID
	began := time.Now()
	if err := conn.SetDeadline(began.Add(resultTimeout)); err != nil {
		return
	}
	lookup := func(jobID string) (wire.ResultResponse, string) {
		resp := r.lookupResult(jobID, requester)
		if len(resp.Files) == 0 {
			return resp, ""
		}
		// the asker now has up to 60s to say which files it wants, and each chunk moved pushes that on
		blob.RefreshDeadline(conn, began, blob.IdleTimeout, resultFilesTimeout)
		dir, err := resultsDirFor(r.node.DataDir(), jobID)
		if err != nil {
			log.Printf("job: %s: results folder: %v", jobID, err)
		}
		return resp, dir
	}
	progress := func(blob.Progress) { blob.RefreshDeadline(conn, began, blob.IdleTimeout, resultFilesTimeout) }
	if err := wire.ServeResult(conn, lookup, progress); err != nil {
		log.Printf("job: result request failed: %v", err)
	}
}

// turns a saved job row into the answer sent back
// a missing job and someone else's job both get {"status":"lost","error":"no record of this job"}
// so a peer can't guess IDs
//
// on bravo; job 3f2b8c1e-… was sent by alpha5-297b (nK7xQ2CNTRL)
//	lookupResult("3f2b8c1e-…", "nK7xQ2CNTRL")   → {Status: "running", Stage: "setting up python 3.12", StageSeconds: 372} while it runs
//	lookupResult("3f2b8c1e-…", "nK7xQ2CNTRL")   → {Status: "done", Output: "hello world\n"} after
//	lookupResult("a7d40e19-…", "nK7xQ2CNTRL")   → {Status: "done", Output: "epoch 10 loss 0.021\n",
//	                                               Files: [{model.pt 10485760 9f2c41…}]} for a run that left a file
//	lookupResult("3f2b8c1e-…", "nT9wL4CNTRL")   → {Status: "lost", Error: "no record of this job"}, not theirs
//	lookupResult("3f2b8c1e-…", "")              → the same lost answer: Tailscale didn't say who is asking
//	lookupResult(any ID, any peer), no database   → the same lost answer
func (r *Runner) lookupResult(jobID, requester string) wire.ResultResponse {
	unknown := wire.ResultResponse{Status: wire.StatusLost, Error: wire.NoRecord}
	if r.node.DB() == nil || requester == "" {
		return unknown
	}
	rec, err := r.node.DB().ReceivedJobFor(jobID, requester) // takes requester as well for security check that the node that is asking for the result is same with which submitted the query
	if err != nil {
		if !errors.Is(err, db.ErrJobNotFound) {
			log.Printf("job: look up result %q: %v", jobID, err)
		}
		return unknown
	}
	resp := wire.ResultResponse{
		Status: wire.ResultStatus(rec.Status),
		Output: rec.Output,
		Error:  rec.Error,
	}
	if resp.Status == wire.StatusRunning {
		resp.Stage, resp.StageSeconds = r.stage.get(jobID, time.Now())
	}
	for _, f := range rec.Files {
		resp.Files = append(resp.Files, wire.ResultFile{Name: f.Name, Size: f.Size, SHA256: f.SHA256})
	}
	return resp
}
