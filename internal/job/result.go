package job

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/edgegrid/edgegrid/internal/blob"
	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/disk"
	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// how often to ask a peer for a result, and how long it may stay silent
// e.g. after 1s, 2s, 4s, 8s, then every 10s, for as long as the peer answers;
// giving up once 10 minutes pass without an answer
// tests pass a shorter one
type pollPlan struct {
	first, max, silence time.Duration
}

var defaultPollPlan = pollPlan{
	first:   time.Second,
	max:     10 * time.Second,
	silence: 10 * time.Minute,
}

// waiting ended because the peer didn't answer for 10 minutes
// the job may still be running, and the peer keeps its result for later
var ErrAwaitTimeout = errors.New("gave up waiting for the job result")

// keeps asking the peer until the job is over, then saves and returns the result
// there's no limit while the peer answers "running", so a 3-hour training run is waited for;
// a failed ask, e.g. the peer is offline, is tried again, and only 10 minutes of those in a row end the wait
// report, if not nil, gets every running answer, e.g. to show the stage
//
//	asks to bravo        answer                                    what happens
//	at 0s                running, "setting up python 3.12", 0s    report, wait 1s
//	at 1s                (can't connect)                           not a failure, wait 2s
//	at 3s                running, "running python train.py", 2s   report, wait 4s
//	at 7s                done, "hello world\n"                      saved on the "sent" row and returned
//
//	running for 3 hours, answering each time   → keeps waiting
//	no answer for 10 min in a row              → "gave up waiting for the job result (last error: …)"
//	bravo answers failed or lost               → returned with a nil error; resp.Err() says why
func (r *Runner) AwaitResult(ctx context.Context, peer discovery.Peer, jobID string, report func(wire.ResultResponse)) (wire.ResultResponse, error) {
	resp, err := awaitResult(
		ctx,
		defaultPollPlan,
		func(ctx context.Context) (wire.ResultResponse, error) {
			return r.askResult(ctx, peer, jobID)
		},
		report)
	if err != nil {
		return resp, err
	}
	r.recordSentResult(jobID, resp)
	return resp, nil
}

// the asking loop, kept apart from dialing so tests can run it
func awaitResult(ctx context.Context, plan pollPlan, ask func(context.Context) (wire.ResultResponse, error), report func(wire.ResultResponse)) (wire.ResultResponse, error) {
	lastHeard := time.Now()
	var lastErr error
	wait := plan.first
	for {
		// one ask may take no longer than the silence left, so a hung dial can't stretch the wait
		askCtx, cancel := context.WithDeadline(ctx, lastHeard.Add(plan.silence))
		resp, err := ask(askCtx)
		cancel()
		switch {
		case ctx.Err() != nil:
			return wire.ResultResponse{}, ctx.Err()
		case err == nil && resp.Status.Finished():
			return resp, nil
		case err == nil:
			lastHeard, lastErr = time.Now(), nil
			if report != nil {
				report(resp)
			}
		default:
			lastErr = err
		}

		left := time.Until(lastHeard.Add(plan.silence))
		if left <= 0 {
			if lastErr != nil {
				return wire.ResultResponse{}, fmt.Errorf("%w (last error: %v)", ErrAwaitTimeout, lastErr)
			}
			return wire.ResultResponse{}, ErrAwaitTimeout
		}
		select {
		case <-ctx.Done():
			return wire.ResultResponse{}, ctx.Err()
		case <-time.After(min(wait, left)):
		}
		wait = min(wait*2, plan.max)
	}
}

// asks a peer once how a job went: connect, say hello, ask, fetch any files, hang up
func (r *Runner) askResult(ctx context.Context, peer discovery.Peer, jobID string) (wire.ResultResponse, error) {
	conn, err := r.node.Open(ctx, peer, discovery.IntentResult)
	if err != nil {
		return wire.ResultResponse{}, err
	}
	defer conn.Close()
	return r.askOver(conn, jobID)
}

// the ask itself, on a connection that has already said hello
// a done answer counts only once every file it lists is saved here, so a failed download is an error
// and the caller asks again later, the same as when the peer can't be reached
//
//	bravo answers running                          → running, nil
//	bravo answers done, no files                   → done, nil
//	bravo answers done with [model.pt], fetched    → done, nil; model.pt is in results/<job-id>/
//	bravo answers done with [model.pt], drop at 60% → error "fetch result files: …"; asked again later
func (r *Runner) askOver(conn net.Conn, jobID string) (wire.ResultResponse, error) {
	began := time.Now()
	if err := conn.SetDeadline(began.Add(resultTimeout)); err != nil {
		return wire.ResultResponse{}, err
	}
	resp, err := wire.AskResult(conn, jobID)
	if err != nil || resp.Status != wire.StatusDone || len(resp.Files) == 0 {
		return resp, err
	}
	if err := r.fetchResultFiles(conn, began, jobID, resp.Files); err != nil {
		return wire.ResultResponse{}, fmt.Errorf("fetch result files: %w", err)
	}
	return resp, nil
}

// saves the result on this node's row for the sent job
// with the other node's reason, e.g. "node restarted" or "no record of this job"
// and, for done, the files it fetched into results/<job-id>/
func (r *Runner) recordSentResult(jobID string, resp wire.ResultResponse) {
	if r.node.DB() == nil {
		return
	}
	var files []db.JobFile
	for _, f := range resp.Files {
		files = append(files, db.JobFile{Name: f.Name, Size: f.Size, SHA256: f.SHA256})
	}
	if err := r.node.DB().RecordJobFinish(db.RoleSent, jobID, db.JobStatus(resp.Status), resp.Output, resp.Error, files); err != nil && !errors.Is(err, db.ErrJobNotFound) {
		log.Printf("job: could not record result of %q: %v", jobID, err)
	}
}

// the folder holding the files each job produced, one folder per job, inside the data folder
//
//	~/.edgegrid/bravo/results/
//	    a7d40e19-5c2b-4f86-9e13-62b8d0f4c5a7/    // train-mnist, done
//	        model.pt                             // 4.2 MB, waiting for alpha5-297b to fetch it
//	        metrics.json
//	    3f2b8c1e-9a4d-4c71-b2e5-7d1f0a6c9e38/    // hello: made no files, so the folder was removed
const jobResultsDir = "results"

// where one job's files go, as a full path, since the run works from a different folder
// the job ID is already checked to be a UUID, so it is safe as a folder name
//
//	dataDir "./data2", job a7d40e19-…  → "/home/bravo/edgegrid/data2/results/a7d40e19-…"
func resultsDirFor(dataDir, jobID string) (string, error) {
	return filepath.Abs(filepath.Join(dataDir, jobResultsDir, jobID))
}

// lists the plain files a run left in its results folder, with their size and hash
// folders and links are skipped and logged: a link could point at any file on this machine
//
//	results/a7d40e19-…/model.pt         4200000 bytes   → listed
//	results/a7d40e19-…/metrics.json     812 bytes       → listed
//	results/a7d40e19-…/checkpoints/     folder          → skipped, "job: a7d40e19-…: skipping checkpoints, not a plain file"
//	results/a7d40e19-…/passwd → /etc/passwd   link      → skipped the same way
//	results/a7d40e19-…/.env                             → skipped, the sender would refuse that name
//	empty folder                                        → nil, nil
func listResultFiles(jobID, dir string) ([]db.JobFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read results folder: %w", err)
	}
	var files []db.JobFile
	for _, e := range entries {
		if !e.Type().IsRegular() {
			log.Printf("job: %s: skipping %s, not a plain file", jobID, e.Name())
			continue
		}
		// the sender only saves names that are already safe file names, e.g. not ".env" or a 200-letter name
		if blob.SafeName(e.Name()) != e.Name() {
			log.Printf("job: %s: skipping %q, the sender couldn't save that name", jobID, e.Name())
			continue
		}
		size, sha, err := disk.HashFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		files = append(files, db.JobFile{Name: e.Name(), Size: size, SHA256: sha})
	}
	return files, nil
}

// deletes job rows older than a week, and the results folders of jobs this node ran for others
// runs each time a job is accepted, so a node that never gets jobs never cleans up
// if this node crashes between the two, the folder stays behind; it holds no secrets, only disk space
//
//	results/a7d40e19-…/model.pt   received, done 8 days ago   → row and folder deleted
//	results/3f2b8c1e-…/model.pt   received, done 2 days ago   → kept, the sender may still fetch it
//	results/c91e…/model.pt        sent, fetched 8 days ago    → row deleted, folder kept for its owner
func (r *Runner) pruneOldResults() {
	ids, err := r.node.DB().PruneJobs(time.Now().Add(-wire.ResultRetention))
	if err != nil {
		log.Printf("job: prune old results: %v", err)
		return
	}
	for _, id := range ids {
		dir, err := resultsDirFor(r.node.DataDir(), id)
		if err == nil {
			err = os.RemoveAll(dir)
		}
		if err != nil {
			log.Printf("job: %s: could not delete old results folder: %v", id, err)
		}
	}
}

// another ask for the same job is already downloading its files, e.g. two background checks
var errFetchInProgress = errors.New("this job's files are already being fetched")

// the folder a sent job's files are saved in, e.g. /home/alpha/.edgegrid/alpha/results/a7d40e19-…
// "" if the path can't be worked out
func (r *Runner) ResultsDir(jobID string) string {
	dir, err := resultsDirFor(r.node.DataDir(), jobID)
	if err != nil {
		return ""
	}
	return dir
}

// downloads a done job's files into results/<job-id>/ on the connection that just got the answer
// files already there with the same size and hash are skipped, so asking twice doesn't download twice
//
//	listed [model.pt metrics.json], folder empty            → wants both
//	listed [model.pt metrics.json], model.pt already saved  → wants only metrics.json
//	listed [model.pt metrics.json], both already saved      → wants nothing, done at once
//	another ask is fetching this job right now              → errFetchInProgress, nothing sent
//	model.pt is 2 GB, 1 GB free                              → "not enough free space …", nothing sent
//
// why r.fetching is needed: two asks for the same job can overlap while one is still downloading
//
//	background against background
//	09:10     worker 1 claims the row, next check 09:30 → done → claims a7d40e19, starts a 25 min download
//	09:30     row still running, so the feeder hands it to worker 2 → done → errFetchInProgress, tries later
//	09:35     worker 1 finishes; the next check finds the files already here and downloads nothing
func (r *Runner) fetchResultFiles(conn net.Conn, began time.Time, jobID string, files []wire.ResultFile) error {
	if _, busy := r.fetching.LoadOrStore(jobID, struct{}{}); busy {
		return errFetchInProgress
	}
	defer r.fetching.Delete(jobID)

	dir, err := resultsDirFor(r.node.DataDir(), jobID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("results folder: %w", err)
	}

	var want []string
	var need int64
	for _, f := range files {
		if size, sha, err := disk.HashFile(filepath.Join(dir, f.Name)); err == nil && size == f.Size && sha == f.SHA256 {
			continue
		}
		want = append(want, f.Name)
		need += f.Size
	}
	if len(want) > 0 {
		if err := disk.CheckRoom(dir, need); err != nil {
			return err
		}
		log.Printf("job: %s: fetching %d file(s), %s, into %s", jobID, len(want), disk.FormatBytes(uint64(need)), dir)
	}

	// the 10s for the answer is over; now 60s with nothing moving, 30 minutes at most
	blob.RefreshDeadline(conn, began, blob.IdleTimeout, resultFilesTimeout)
	progress := func(blob.Progress) { blob.RefreshDeadline(conn, began, blob.IdleTimeout, resultFilesTimeout) }
	return wire.FetchResultFiles(conn, files, want, dir, progress)
}
