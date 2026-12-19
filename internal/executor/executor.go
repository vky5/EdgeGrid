package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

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
//
//	Run(ctx, ".../runs/a7d40e19-…", [python3 train.py], ".../results/a7d40e19-…")
//	    → "epoch 1 loss 0.21\n…", nil; model.pt is left in outDir
//	command exits 1               → nil, "[python3 train.py]: exit status 1 (stderr: \"…\")"
//	"python" isn't installed       → nil, "[python train.py]: exec: \"python\": executable file not found in $PATH (stderr: \"\")"
//	ctx cancelled mid-run          → nil, "[sleep 30]: signal: killed (stderr: \"\")"
//	prints 3 MiB                   → the last 1 MiB, nil; the start is dropped
func Run(ctx context.Context, dir string, command []string, outDir string) ([]byte, error) {
	if len(command) == 0 {
		return nil, errors.New("executor: job has no command")
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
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
