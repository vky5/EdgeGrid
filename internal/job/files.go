package job

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/edgegrid/edgegrid/internal/blob"
	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/disk"
	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// the folder holding each job's files while it runs, inside the data folder, e.g. runs/<job-id>
const jobRunsDir = "runs"

// how long a job's files may take to arrive in all, the same 30 minutes as any sent file
const jobFilesTimeout = blob.MaxTransferTime

// refuses a job whose files are too big in total, or won't fit on this node's disk with 256 MB to spare
// the cap is the same max_blob_bytes as for a single sent file, 10 GB unless set
// only the files sent are counted, not what the run writes later
//
//	7 files, 52.5 MiB in total, 2 GB free         → nil
//	7 files, 52.5 MiB in total, 200 MB free       → "not enough free space: need 308.5 MiB (files 52.5 MiB plus 256.0 MiB spare), have 200.0 MiB"
//	2 files, 8 GB + 4 GB                          → "job files are more than 10737418240 bytes in total; this node accepts at most 10737418240"
func (r *Runner) checkJobSpace(label string, files []wire.File) error {
	limit := blob.MaxFileBytes(r.node.DataDir())
	var total int64
	for _, f := range files {
		// compared before adding, so huge sizes from a peer can't wrap the total around
		if f.Size > limit-total {
			log.Printf("job: refused job from %s: files over the %d-byte limit", label, limit)
			return fmt.Errorf("job files are more than %d bytes in total; this node accepts at most %d", limit, limit)
		}
		total += f.Size
	}

	dir := filepath.Join(r.node.DataDir(), jobRunsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("job: runs folder %s: %v", dir, err)
		return errors.New("this node could not store the job's files")
	}
	if err := disk.CheckRoom(dir, total); err != nil {
		log.Printf("job: refused job from %s: %v", label, err)
		return err
	}
	return nil
}

// where a job's files land and its command will run, as a full path
// the job ID is already checked to be a UUID, so it is safe as a folder name
//
//	dataDir "./data2", job a7d40e19-…  → "/home/bravo/edgegrid/data2/runs/a7d40e19-…"
func jobDirFor(dataDir, jobID string) (string, error) {
	return filepath.Abs(filepath.Join(dataDir, jobRunsDir, jobID))
}

// asks for all of a job's files right after the yes, and saves each one under runs/<job-id>/
// each file must match the offer's size and sha256; it is written under a hidden name and renamed once checked,
// and a job path can never be hidden, so that name can't clash with another file of the job
//
//	offer [train.py data/MNIST/raw/train-images-idx3-ubyte]
//	    → runs/a7d40e19-…/train.py, runs/a7d40e19-…/data/MNIST/raw/train-images-idx3-ubyte
//	sender sends a train.py whose size or hash differs from its offer → refused before any chunk, error
//	connection drops halfway                                         → error; the caller deletes the folder
//	nothing moves for 60s, or 30 minutes pass in all                 → error, the same way
func (r *Runner) receiveJobFiles(conn net.Conn, t *wire.Job, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("job folder: %w", err)
	}

	// nothing is kept from earlier attempts yet, so every file is wanted
	want := make([]string, len(t.Files))
	byPath := make(map[string]wire.File, len(t.Files))
	for i, f := range t.Files {
		want[i] = f.Path
		byPath[f.Path] = f
	}

	began := time.Now()
	blob.RefreshDeadline(conn, began, blob.IdleTimeout, jobFilesTimeout)
	defer conn.SetDeadline(time.Time{}) //nolint:errcheck // best-effort clear
	if err := wire.WriteWant(conn, want); err != nil {
		return err
	}
	progress := func(blob.Progress) { blob.RefreshDeadline(conn, began, blob.IdleTimeout, jobFilesTimeout) }

	for _, p := range want {
		listed := byPath[p]
		final := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
			return fmt.Errorf("folder for %s: %w", p, err)
		}
		part := filepath.Join(filepath.Dir(final), "."+filepath.Base(final)+".part")
		accept := func(m *blob.Manifest) (string, error) {
			if m.Name != path.Base(p) || m.Size != listed.Size || m.SHA256 != listed.SHA256 {
				return "", fmt.Errorf("%s doesn't match the offer (got %d bytes %.12s…, offered %d bytes %.12s…)",
					p, m.Size, m.SHA256, listed.Size, listed.SHA256)
			}
			return part, nil
		}
		if _, err := blob.Receive(conn, accept, progress); err != nil {
			os.Remove(part)
			return fmt.Errorf("receive %s: %w", p, err)
		}
		if err := os.Rename(part, final); err != nil {
			os.Remove(part)
			return fmt.Errorf("save %s: %w", p, err)
		}
	}
	return nil
}

// takes a job's files after the yes, then runs it in the background like any job
// the slot is freed and the job's folder deleted once the run ends, or at once if the files don't arrive
//
//	all files arrive          → the run starts; the connection can close
//	a file is wrong or late   → failed, "job files didn't arrive", the reason in this node's log
func (r *Runner) takeJob(conn net.Conn, t *wire.Job, label string) {
	dir, err := jobDirFor(r.node.DataDir(), t.ID)
	if err == nil {
		err = r.receiveJobFiles(conn, t, dir)
	}
	if err != nil {
		if dir != "" {
			os.RemoveAll(dir)
		}
		r.jobSlot.Release()
		// the reason can name this node's folders, so it goes to the log, not to the sender
		log.Printf("job: %q (%s) from %s: files didn't arrive: %v", t.ID, t.Kind, label, err)
		r.finishJob(t, db.JobFailed, nil, "job files didn't arrive", nil)
		return
	}
	log.Printf("job: %q (%s) from %s: %d file(s) arrived, running %v", t.ID, t.Kind, label, len(t.Files), t.Run)
	r.runs.Go(func() {
		defer r.jobSlot.Release()
		defer os.RemoveAll(dir)
		r.runJob(t, label)
	})
}

// the sender's half after the yes: reads which files the peer wants and sends each from dir
// each file is checked against the offer again first, so a file saved after listing is caught here with a clear reason
//
//	want [train.py data/x.bin]                     → both sent, nil
//	train.py edited after ListFiles             → "train.py changed after it was listed; send again"
//	data/x.bin replaced by a link after listing    → "data/x.bin is no longer a plain file"
//	peer refuses or drops a file                   → that error
func (r *Runner) sendJobFiles(conn net.Conn, t *wire.Job, dir, peerName string) error {
	began := time.Now()
	blob.RefreshDeadline(conn, began, blob.IdleTimeout, jobFilesTimeout)
	defer conn.SetDeadline(time.Time{}) //nolint:errcheck // best-effort clear

	want, err := wire.ReadWant(conn, t.Files)
	if err != nil {
		return err
	}
	byPath := make(map[string]wire.File, len(t.Files))
	var total int64
	for _, f := range t.Files {
		byPath[f.Path] = f
	}
	for _, p := range want {
		total += byPath[p].Size
	}
	log.Printf("job: %q: sending %d file(s), %s, to %s", t.ID, len(want), disk.FormatBytes(uint64(total)), peerName)
	progress := func(blob.Progress) { blob.RefreshDeadline(conn, began, blob.IdleTimeout, jobFilesTimeout) }

	for _, p := range want {
		listed := byPath[p]
		full := filepath.Join(dir, filepath.FromSlash(p))
		if fi, err := os.Lstat(full); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		} else if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is no longer a plain file", p)
		}
		m, err := blob.BuildManifest(full, "application/octet-stream", 0)
		if err != nil {
			return err
		}
		if m.Size != listed.Size || m.SHA256 != listed.SHA256 {
			return fmt.Errorf("%s changed after it was listed; send again", p)
		}
		if err := blob.Send(conn, full, m, progress); err != nil {
			return fmt.Errorf("send %s: %w", p, err)
		}
	}
	return nil
}
