package executor

import (
	"context"
	"errors"
	"fmt"
)

// the name of a way to run a job, e.g. "bare"
type RuntimeName string

const RuntimeBare RuntimeName = "bare"

// the variable a run reads to know where to save files for the sender, e.g. model.pt
//
//	# train.py
//	out = os.environ["EDGEGRID_OUTPUT_DIR"]          # ~/.edgegrid/bravo/results/a7d40e19-…
//	torch.save(model.state_dict(), os.path.join(out, "model.pt"))
const OutputDirEnv = "EDGEGRID_OUTPUT_DIR"

// a way to run a job's command, e.g. as a plain process (Bare)
// env holds extra variables on top of the node's own, e.g. ["EDGEGRID_OUTPUT_DIR=/home/bravo/.edgegrid/bravo/results/a7d40e19-…"]
type Runtime interface {
	Name() RuntimeName
	Run(ctx context.Context, workDir string, entrypoint []string, input []byte, env []string) ([]byte, error)
}

// runs jobs with the runtimes this node has, today only Bare
type Executor struct {
	runtimes map[RuntimeName]Runtime
}

func New(runtimes ...Runtime) *Executor {
	e := &Executor{runtimes: make(map[RuntimeName]Runtime, len(runtimes))}
	for _, r := range runtimes {
		e.runtimes[r.Name()] = r
	}
	return e
}

// runs a job's own command once, in the folder its files were saved to, as a plain process
// a panic in the runtime becomes an error, not a crashed node; dir is left for the caller to delete
//
//	RunJob(ctx, ".../runs/a7d40e19-…", [python train.py], nil, ".../results/a7d40e19-…")
//	    → "epoch 1 loss 0.21\n…", nil; model.pt is left in outDir
//	command exits 1                   → nil, "bare: [python train.py]: exit status 1 (stderr: \"…\")"
//	"python" isn't installed           → nil, "bare: [python train.py]: exec: \"python\": executable file not found in $PATH"
//	ctx cancelled mid-run              → nil, "…: signal: killed …"
func (e *Executor) RunJob(ctx context.Context, dir string, command []string, input []byte, outDir string) (out []byte, err error) {
	rt, ok := e.runtimes[RuntimeBare]
	if !ok {
		return nil, errors.New("executor: this node can't run plain processes")
	}
	if len(command) == 0 {
		return nil, errors.New("executor: job has no command")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("executor: job %v panicked: %v", command, r)
		}
	}()
	var env []string
	if outDir != "" {
		env = append(env, OutputDirEnv+"="+outDir)
	}
	return rt.Run(ctx, dir, command, input, env)
}
