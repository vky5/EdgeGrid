package main

import (
	"strings"
	"testing"

	"github.com/edgegrid/edgegrid/internal/job/wire"
)

func TestParseJobArgs(t *testing.T) {
	cases := []struct {
		args string
		dir  string
		kind string
		run  string
		env  string // kind:version, or "" for none
		err  string
	}{
		{"--dir ./mnist-job -- python train.py --epochs 3", "./mnist-job", "mnist-job", "python train.py --epochs 3", "", ""},
		{"--dir ./mnist-job --kind train-mnist -- python train.py", "./mnist-job", "train-mnist", "python train.py", "", ""},
		{"--dir ./mnist-job --env python:3.12 -- python train.py", "./mnist-job", "mnist-job", "python train.py", "python:3.12", ""},
		{"--dir ./mnist-job --env python:3.12.8 -- python train.py", "./mnist-job", "mnist-job", "python train.py", "python:3.12.8", ""},
		{"--dir ./mnist-job python train.py", "./mnist-job", "mnist-job", "python train.py", "", ""},
		{"--dir . -- python train.py", ".", "edgegrid", "python train.py", "", ""}, // run from the repo folder
		{"--dir ./mnist-job --", "", "", "", "", "nothing to run"},
		{"--dir ./mnist-job", "", "", "", "", "nothing to run"},
		{"--kind x -- python train.py", "", "", "", "", "--dir is required"},
		{"--nope -- python", "", "", "", "", "flag provided but not defined"},
		{"--dir ./mnist-job --env python -- python train.py", "", "", "", "", "--env wants kind:version"},
		{"--dir ./mnist-job --env :3.12 -- python train.py", "", "", "", "", "--env wants kind:version"},
		{"--dir ./mnist-job --env python: -- python train.py", "", "", "", "", "--env wants kind:version"},
	}
	for _, c := range cases {
		got, err := parseJobArgs(strings.Fields(c.args))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: err = %v, want it to contain %q", c.args, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.args, err)
			continue
		}
		env := ""
		if got.env != nil {
			env = got.env.Kind + ":" + got.env.Version
		}
		if got.dir != c.dir || got.kind != c.kind || strings.Join(got.run, " ") != c.run || env != c.env {
			t.Errorf("%q: got %+v, env %q", c.args, got, env)
		}
	}
}

func TestRequirementsWarning(t *testing.T) {
	withReqs := []wire.File{{Path: "train.py"}, {Path: "requirements.txt"}}
	nested := []wire.File{{Path: "train.py"}, {Path: "lib/requirements.txt"}} // only the folder's own top-level file counts
	py := &wire.Env{Kind: "python", Version: "3.12"}
	cases := []struct {
		name  string
		files []wire.File
		env   *wire.Env
		warn  bool
	}{
		{"requirements.txt, no --env", withReqs, nil, true},
		{"requirements.txt, --env python:3.12", withReqs, py, false},
		{"requirements.txt, --env of another kind", withReqs, &wire.Env{Kind: "rust", Version: "1.80"}, true},
		{"no requirements.txt", []wire.File{{Path: "train.py"}}, nil, false},
		{"requirements.txt only in a subfolder", nested, nil, false},
	}
	for _, c := range cases {
		if got := requirementsWarning(c.files, c.env) != ""; got != c.warn {
			t.Errorf("%s: warned = %v, want %v", c.name, got, c.warn)
		}
	}
}
