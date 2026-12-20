package job

import (
	"context"
	"fmt"

	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/profile"
	"github.com/edgegrid/edgegrid/internal/python"
)

// what this node can do for one environment kind
type envKind struct {
	// refuses a version this kind can't set up, at the offer before any files move
	check func(version string) error
	// builds the env for the job's folder and returns the command that runs run inside it, plus its extra settings
	prepare func(ctx context.Context, root, jobDir, version string, run []string) (command, env []string, err error)
}

// the environment kinds this node can set up
// a new kind, e.g. "rust", is one more entry here plus its own package
var envKinds = map[string]envKind{
	"python": {check: python.CheckVersion, prepare: python.Prepare},
}

// the folder envs and their tools live in, ~/.edgegrid, shared by every profile; tests point it elsewhere
var envRoot = profile.Root

// refuses an env this node can't set up; B runs it at the offer before any files move, A before sending
//
//	nil                                    → nil; the command runs as it is
//	{"kind":"python","version":"3.12"}     → nil
//	{"kind":"python","version":"3"}        → `python env: "3" is not a version like 3.12 or 3.12.8`
//	{"kind":"rust","version":"1.80"}       → `this edgegrid can't set up "rust" environments`
func CheckEnv(e *wire.Env) error {
	if e == nil {
		return nil
	}
	k, ok := envKinds[e.Kind]
	if !ok {
		return fmt.Errorf("this edgegrid can't set up %q environments", e.Kind)
	}
	return k.check(e.Version)
}

// the command to run for a job and its extra settings, after building its env if it asked for one
//
//	no env                              → [python train.py], nil, nil
//	{"kind":"python","version":"3.12"}  → [~/.edgegrid/tools/uv-0.14.0/uv run … -- python train.py], [UV_CACHE_DIR=… …], nil
//	the env build fails                 → nil, nil, `python env: …`
func commandFor(ctx context.Context, t *wire.Job, jobDir string) (command, env []string, err error) {
	if t.Env == nil {
		return t.Run, nil, nil
	}
	k, ok := envKinds[t.Env.Kind]
	if !ok { // already refused at the offer; kept so a missing entry fails instead of crashing
		return nil, nil, fmt.Errorf("this edgegrid can't set up %q environments", t.Env.Kind)
	}
	root, err := envRoot()
	if err != nil {
		return nil, nil, fmt.Errorf("%s env: %w", t.Env.Kind, err)
	}
	return k.prepare(ctx, root, jobDir, t.Env.Version, t.Run)
}
