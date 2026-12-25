package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job"
	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/node"
	"github.com/edgegrid/edgegrid/internal/profile"
	"github.com/edgegrid/edgegrid/internal/tui/dashboard"
)

// how `job send` is used, printed with any mistake in its arguments
const jobSendUsage = "usage: edgegrid job send --dir <folder> [--kind name] [--env python:3.12] -- <command...>"

// runs `edgegrid job send --dir <folder> [--kind name] [--env python:3.12] -- <command...>`, e.g. edgegrid job send --dir ./mnist-job -- python3 train.py
func runJob(args []string) {
	if len(args) == 0 || args[0] != "send" {
		fmt.Fprintln(os.Stderr, jobSendUsage)
		os.Exit(1)
	}
	sendJobFromArgs(args[1:])
}

// reads `job send --dir ...`, lists the folder and sends it as a job
//
//	$ edgegrid job send --dir ./mnist-job --kind train-mnist -- python train.py
//	dispatching job a7d40e19-… (train-mnist, 7 file(s), 52.5 MiB) to 1 peer(s)...
//	accepted by bravo, waiting for the result (Ctrl+C stops waiting, not the job)
//
//	$ edgegrid job send --dir ./mnist-job -- python train.py   // train.py saved again mid-upload, exits 1
//	dispatch failed: upload to bravo broke: train.py changed after it was listed; send again
func sendJobFromArgs(args []string) {
	j, err := parseJobArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n%s\n", err, jobSendUsage)
		os.Exit(1)
	}
	t, err := job.NewFolderJob(j.dir, j.kind, j.run, j.env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	if warning := requirementsWarning(t.Files, j.env); warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}
	runJobSend(t, j.dir)
}

// offers a job to the online peers until one takes it, then waits for that one result, for trying it by hand
// it only needs the tailnet, not the listener, since it never receives a job itself
//
//	$ edgegrid job send --dir ./mnist-job -- python3 train.py   // bravo online, old-laptop offline and skipped
//	dispatching job 3f2b8c1e-… (mnist-job, 7 file(s), 52.5 MiB) to 1 peer(s)...
//	accepted by bravo, waiting for the result (Ctrl+C stops waiting, not the job)
//	test accuracy 0.9788
//	saved 2 file(s) to ~/.edgegrid/primary/results/3f2b8c1e-…:      // on stderr
//
//	$ edgegrid job send --dir ./job -- sh fail.sh               // exits 1
//	…
//	bravo: job failed: [sh fail.sh]: exit status 3 (stderr: "boom\n")
//
//	$ edgegrid job send --dir ./job -- python3 train.py         // bravo hasn't allowed us, exits 1
//	dispatch failed: bravo: peer refused the transfer: this node is not accepting jobs from you
//	no peer accepted the job
func runJobSend(t *wire.Job, jobDir string) {
	cfg := profile.LoadConfig()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	nodeAgent, closeLog, err := node.NewWithLogging(ctx, cfg, nil, false)
	if err != nil {
		log.Fatalf("failed to initialize EdgeGrid agent: %v", err)
	}
	defer closeLog()
	defer nodeAgent.Close()
	jobs := job.New(nodeAgent, cfg.JobCheckWorkers)
	defer jobs.Close()

	progress := &stagePrinter{out: os.Stderr}
	peer, resp, err := jobs.Send(ctx, t, jobDir, job.SendSteps{
		Dispatching: func(t *wire.Job, peers int) {
			var total int64
			for _, f := range t.Files {
				total += f.Size
			}
			fmt.Printf("dispatching job %s (%s, %d file(s), %.1f MiB) to %d peer(s)...\n",
				t.ID, t.Kind, len(t.Files), float64(total)/(1<<20), peers)
		},
		Accepted: func(peer discovery.Peer) {
			fmt.Printf("accepted by %s, waiting for the result (Ctrl+C stops waiting, not the job)\n", peer.Hostname)
		},
		Running: progress.report,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := resp.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", peer.Hostname, err)
		os.Exit(1)
	}
	os.Stdout.Write(resp.Output)
	// on stderr, so piping the output somewhere still gets only the output
	if len(resp.Files) > 0 {
		dir := jobs.ResultsDir(t.ID)
		fmt.Fprintf(os.Stderr, "saved %d file(s) to %s:\n", len(resp.Files), dir)
		for _, f := range resp.Files {
			fmt.Fprintf(os.Stderr, "  %s  %d bytes\n", f.Name, f.Size)
		}
	}
}

// connects the dashboard's Jobs tab to this node's job runner and job database
// the tab sends through the same jobs.Send as `job send`, so both travel the same path
func dashboardJobs(jobs *job.Runner, store *db.Store) dashboard.JobsFuncs {
	f := dashboard.JobsFuncs{
		Send: func(ctx context.Context, dir string, run []string, env *wire.Env, progress func(dashboard.JobProgress)) (dashboard.JobOutcome, error) {
			abs, err := filepath.Abs(dir)
			if err != nil {
				return dashboard.JobOutcome{}, err
			}
			t, err := job.NewFolderJob(abs, filepath.Base(abs), run, env)
			if err != nil {
				return dashboard.JobOutcome{}, err
			}
			var peerName string
			peer, resp, err := jobs.Send(ctx, t, abs, job.SendSteps{
				Accepted: func(p discovery.Peer) {
					peerName = p.Hostname
					progress(dashboard.JobProgress{JobID: t.ID, Peer: peerName})
				},
				Running: func(r wire.ResultResponse) {
					progress(dashboard.JobProgress{JobID: t.ID, Peer: peerName, Stage: r.Stage, StageSeconds: r.StageSeconds})
				},
			})
			return dashboard.JobOutcome{JobID: t.ID, Peer: peer.Hostname, Result: resp, ResultsDir: jobs.ResultsDir(t.ID)}, err
		},
	}
	if store != nil {
		f.Recent = store.RecentJobs
	}
	return f
}

// how often the same stage is shown again while it lasts
const stageRepeat = time.Minute

// prints what the other node says the job is doing, on stderr so the job's output can still be piped
// a new stage is printed at once; the same stage again only once a minute, with how long it has taken
//
//	answers every 10s                                 printed
//	"setting up python 3.12", 0s                      setting up python 3.12
//	"setting up python 3.12", 10s … 50s               (nothing)
//	"setting up python 3.12", 60s                     setting up python 3.12 (1m so far)
//	"running python train.py", 4s                     running python train.py
//	no stage, from a node older than stages           (nothing)
type stagePrinter struct {
	out       io.Writer
	stage     string // the stage printed last
	printedAt int    // its seconds when it was last printed
}

func (p *stagePrinter) report(resp wire.ResultResponse) {
	switch {
	case resp.Stage == "":
		return
	case resp.Stage != p.stage:
		fmt.Fprintln(p.out, resp.Stage)
	case time.Duration(resp.StageSeconds-p.printedAt)*time.Second >= stageRepeat:
		fmt.Fprintf(p.out, "%s (%s so far)\n", resp.Stage, roughDuration(resp.StageSeconds))
	default:
		return
	}
	p.stage, p.printedAt = resp.Stage, resp.StageSeconds
}

// a duration cut to whole minutes once it passes one, e.g. 45 → "45s", 372 → "6m", 4380 → "1h13m"
func roughDuration(seconds int) string {
	d := time.Duration(seconds) * time.Second
	switch {
	case d < time.Minute:
		return d.String()
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

// what `edgegrid job send --dir ...` was asked to send
type jobArgs struct {
	dir  string    // the job folder on this machine
	kind string    // the job's name in history and logs
	run  []string  // the command the other node runs, everything after --
	env  *wire.Env // what the other node sets up first, e.g. python 3.12; nil runs it as it is
}

// reads the arguments after `job send` for a job
//
//	--dir ./mnist-job -- python train.py --epochs 3        → dir ./mnist-job, kind mnist-job, run [python train.py --epochs 3]
//	--dir ./mnist-job --kind train-mnist -- python train.py → kind train-mnist
//	--dir ./mnist-job --env python:3.12 -- python train.py → env {python 3.12}
//	--dir ./mnist-job --env python -- python train.py      → "--env wants kind:version, e.g. python:3.12"
//	--dir ./mnist-job python train.py                       → the same as with --, since flags stop at the first word that isn't one
//	--dir ./mnist-job --                                    → "nothing to run after --"
//	--kind x -- python train.py                             → "--dir is required"
func parseJobArgs(args []string) (jobArgs, error) {
	fs := flag.NewFlagSet("job send", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "the job folder to send")
	kind := fs.String("kind", "", "the job's name in history, the folder name if left out")
	env := fs.String("env", "", "what the other node sets up before running, as kind:version, e.g. python:3.12")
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
	if *env != "" {
		kind, version, ok := strings.Cut(*env, ":")
		if !ok || kind == "" || version == "" {
			return jobArgs{}, errors.New("--env wants kind:version, e.g. python:3.12")
		}
		j.env = &wire.Env{Kind: kind, Version: version}
	}
	if j.kind == "" {
		abs, err := filepath.Abs(j.dir)
		if err != nil {
			return jobArgs{}, err
		}
		j.kind = filepath.Base(abs)
	}
	return j, nil
}

// a warning when the folder brings a requirements.txt that the other node won't install, or "" if there's nothing to say
//
//	requirements.txt in the folder, no --env          → "warning: requirements.txt found but no --env python:<version>: the other node won't install it"
//	requirements.txt in the folder, --env python:3.12 → ""
//	no requirements.txt                           → ""
func requirementsWarning(files []wire.File, env *wire.Env) string {
	if env != nil && env.Kind == "python" {
		return ""
	}
	for _, f := range files {
		if f.Path == "requirements.txt" {
			return "warning: requirements.txt found but no --env python:<version>: the other node won't install it"
		}
	}
	return ""
}
