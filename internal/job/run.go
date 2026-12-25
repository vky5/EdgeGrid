package job

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// runs an accepted job and saves how it ended, with any files it left for the sender
// the results folder is kept only for a done run that left files in it
//
//	train-mnist writes model.pt, prints "epoch 5 loss 0.03"   → done, output and [model.pt] saved, folder kept
//	env python 3.12, requirements.txt names torch            → torch installed first, then the same as above
//	env python 3.12, requirements.txt names a missing package → failed, "python env: × No solution found …"; train.py never runs
//	hello prints "hello world", writes nothing                → done, no files, folder removed
//	fail exits 3 after writing half a model.pt                → failed, folder removed
//	node shuts down mid-run                                   → lost, folder removed
func (r *Runner) runJob(t *wire.Job, label string) {
	defer r.stage.clear(t.ID)
	outDir, err := resultsDirFor(r.node.DataDir(), t.ID)
	if err == nil {
		err = os.MkdirAll(outDir, 0o700)
	}
	if err != nil {
		log.Printf("job: %q (kind=%s) from %s: results folder: %v", t.ID, t.Kind, label, err)
		r.finishJob(t, db.JobFailed, nil, "this node could not make a results folder", nil)
		return
	}

	var out []byte
	var dir string
	var command, env []string
	if dir, err = jobDirFor(r.node.DataDir(), t.ID); err == nil {
		if t.Env != nil {
			log.Printf("job: %q (kind=%s) from %s: setting up %s %s", t.ID, t.Kind, label, t.Env.Kind, t.Env.Version)
			r.stage.set(t.ID, setupStage(t.Env), time.Now())
		}
		command, env, err = commandFor(r.runCtx, t, dir)
	}
	if err == nil {
		r.stage.set(t.ID, runStage(t.Run), time.Now())
		out, err = runCommand(r.runCtx, dir, command, outDir, env)
	}
	if err != nil {
		os.RemoveAll(outDir)
		log.Printf("job: %q (kind=%s) from %s failed: %v", t.ID, t.Kind, label, err)
		status := db.JobFailed
		if r.runCtx.Err() != nil {
			status = db.JobLost
		}
		r.finishJob(t, status, nil, err.Error(), nil)
		return
	}

	files, err := listResultFiles(t.ID, outDir)
	if err != nil {
		os.RemoveAll(outDir)
		log.Printf("job: %q (kind=%s) from %s: %v", t.ID, t.Kind, label, err)
		r.finishJob(t, db.JobFailed, nil, "could not read the result files: "+err.Error(), nil)
		return
	}
	if len(files) == 0 {
		os.RemoveAll(outDir)
	}
	log.Printf("job: %q (kind=%s) from %s finished: %q, %d file(s)", t.ID, t.Kind, label, out, len(files))
	r.finishJob(t, db.JobDone, out, "", files)
}

// saves how a job ended
// if this fails the row shows running until the next restart marks it lost, so it is logged
func (r *Runner) finishJob(t *wire.Job, status db.JobStatus, out []byte, errMsg string, files []db.JobFile) {
	if err := r.node.DB().RecordJobFinish(db.RoleReceived, t.ID, status, out, errMsg, files); err != nil {
		log.Printf("job: %q: could not store its result, dispatcher will see it running: %v", t.ID, err)
	}
}

// the variable a run reads to know where to save files for the sender, e.g. model.pt
//
//	# train.py
//	out = os.environ["EDGEGRID_OUTPUT_DIR"]          # ~/.edgegrid/bravo/results/a7d40e19-…
//	torch.save(model.state_dict(), os.path.join(out, "model.pt"))
const OutputDirEnv = "EDGEGRID_OUTPUT_DIR"

// how much of a run's printed output is held in memory, the last 1 MiB; earlier output is dropped
// so one noisy process can't eat all the memory, and the end of a log, where the result is, survives
const maxOutput = 1 << 20

// how much of a run's error output is kept for the error message, the last 4 KiB
// the end is kept because that's where a crash says what went wrong, e.g. a Python traceback's last line
const maxErrOutput = 4 << 10

// runs a job's command once as a plain process with this node's permissions, in the folder its files were saved to
// the command is looked up on this node's PATH, with no shell; dir is left for the caller to delete
// env is added to this node's own settings, e.g. [UV_CACHE_DIR=…] for a Python env; nil adds nothing
//
//	runCommand(ctx, ".../runs/a7d40e19-…", [python3 train.py], ".../results/a7d40e19-…", nil)
//	    → "epoch 1 loss 0.21\n…", nil; model.pt is left in outDir
//	command exits 1               → nil, "[python3 train.py]: exit status 1 (stderr: \"…\")"
//	"python" isn't installed       → nil, "[python train.py]: exec: \"python\": executable file not found in $PATH (stderr: \"\")"
//	ctx cancelled mid-run          → nil, "[sleep 30]: signal: killed (stderr: \"\")"
//	prints 3 MiB                   → the last 1 MiB, nil; the start is dropped
func runCommand(ctx context.Context, dir string, command []string, outDir string, env []string) ([]byte, error) {
	if len(command) == 0 {
		return nil, errors.New("job: no command to run")
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if outDir != "" {
		cmd.Env = append(cmd.Env, OutputDirEnv+"="+outDir)
	}

	stdout, stderr := &tailBuffer{limit: maxOutput}, &tailBuffer{limit: maxErrOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr

	// or a child process that keeps the output open would hang the run after it is cancelled
	cmd.WaitDelay = 5 * time.Second

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%v: %w (stderr: %q)", command, err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// keeps only the last limit bytes written, dropping older ones, and never fails a write
// so a chatty process is never killed for printing too much
// it holds up to twice the limit and trims back now and then, so most writes don't copy anything
//
//	limit 10, writes "hello " then "world, bye\n"   → Bytes() = "orld, bye\n"
//	limit 10, writes "hi\n"                          → Bytes() = "hi\n"
type tailBuffer struct {
	buf   []byte
	limit int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= t.limit {
		t.buf = append(t.buf[:0], p[len(p)-t.limit:]...)
		return n, nil
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*t.limit {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.limit:]...)
	}
	return n, nil
}

func (t *tailBuffer) Bytes() []byte {
	if len(t.buf) > t.limit {
		return t.buf[len(t.buf)-t.limit:]
	}
	return t.buf
}

func (t *tailBuffer) String() string { return string(t.Bytes()) }
