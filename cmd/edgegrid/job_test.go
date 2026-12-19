package main

import (
	"strings"
	"testing"
)

func TestParseJobArgs(t *testing.T) {
	cases := []struct {
		args string
		dir  string
		kind string
		run  string
		err  string
	}{
		{"--dir ./mnist-job -- python train.py --epochs 3", "./mnist-job", "mnist-job", "python train.py --epochs 3", ""},
		{"--dir ./mnist-job --kind train-mnist -- python train.py", "./mnist-job", "train-mnist", "python train.py", ""},
		{"--dir ./mnist-job python train.py", "./mnist-job", "mnist-job", "python train.py", ""},
		{"--dir . -- python train.py", ".", "edgegrid", "python train.py", ""}, // run from the repo folder
		{"--dir ./mnist-job --", "", "", "", "nothing to run"},
		{"--dir ./mnist-job", "", "", "", "nothing to run"},
		{"--kind x -- python train.py", "", "", "", "--dir is required"},
		{"--nope -- python", "", "", "", "flag provided but not defined"},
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
		if got.dir != c.dir || got.kind != c.kind || strings.Join(got.run, " ") != c.run {
			t.Errorf("%q: got %+v", c.args, got)
		}
	}
}
