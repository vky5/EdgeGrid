package main

import (
	"errors"
	"flag"
	"io"
	"path/filepath"
)

// what `edgegrid task send --dir ...` was asked to send
type jobArgs struct {
	dir  string   // the job folder on this machine
	kind string   // the job's name in history and logs
	run  []string // the command the other node runs, everything after --
}

// reads the arguments after `task send` for a job
//
//	--dir ./mnist-job -- python train.py --epochs 3        → dir ./mnist-job, kind mnist-job, run [python train.py --epochs 3]
//	--dir ./mnist-job --kind train-mnist -- python train.py → kind train-mnist
//	--dir ./mnist-job python train.py                       → the same as with --, since flags stop at the first word that isn't one
//	--dir ./mnist-job --                                    → "nothing to run after --"
//	--kind x -- python train.py                             → "--dir is required"
func parseJobArgs(args []string) (jobArgs, error) {
	fs := flag.NewFlagSet("task send", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "the job folder to send")
	kind := fs.String("kind", "", "the job's name in history, the folder name if left out")
	if err := fs.Parse(args); err != nil {
		return jobArgs{}, err
	}
	if *dir == "" {
		return jobArgs{}, errors.New("--dir is required")
	}
	if fs.NArg() == 0 {
		return jobArgs{}, errors.New("nothing to run after --")
	}
	j := jobArgs{dir: *dir, kind: *kind, run: fs.Args()}
	if j.kind == "" {
		abs, err := filepath.Abs(j.dir)
		if err != nil {
			return jobArgs{}, err
		}
		j.kind = filepath.Base(abs)
	}
	return j, nil
}
