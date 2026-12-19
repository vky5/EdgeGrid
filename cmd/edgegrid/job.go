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
	"syscall"

	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job"
	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/node"
	"github.com/edgegrid/edgegrid/internal/profile"
)

// runs `edgegrid job send --dir <folder> [--kind name] -- <command...>`, e.g. edgegrid job send --dir ./mnist-job -- python3 train.py
func runJob(args []string) {
	if len(args) == 0 || args[0] != "send" {
		fmt.Fprintln(os.Stderr, "usage: edgegrid job send --dir <folder> [--kind name] -- <command...>")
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
		fmt.Fprintf(os.Stderr, "%v\nusage: edgegrid job send --dir <folder> [--kind name] -- <command...>\n", err)
		os.Exit(1)
	}
	files, err := wire.ListFiles(j.dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reading %s: %v\n", j.dir, err)
		os.Exit(1)
	}
	t, err := wire.New(j.kind, j.run)
	if err != nil {
		log.Fatalf("building job: %v", err)
	}
	t.Files = files
	if err := t.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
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

	lc, err := nodeAgent.LocalClient()
	if err != nil {
		log.Fatalf("local client: %v", err)
	}

	peers, err := discovery.Snapshot(ctx, lc)
	if err != nil {
		log.Fatalf("peer snapshot: %v", err)
	}

	var online []discovery.Peer
	for _, p := range peers {
		if p.Online {
			online = append(online, p)
		}
	}
	if len(online) == 0 {
		fmt.Println("no online peers to dispatch to")
		return
	}

	var total int64
	for _, f := range t.Files {
		total += f.Size
	}
	fmt.Printf("dispatching job %s (%s, %d file(s), %.1f MiB) to %d peer(s)...\n",
		t.ID, t.Kind, len(t.Files), float64(total)/(1<<20), len(online))
	peer, err := jobs.Dispatch(ctx, online, t, jobDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dispatch failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("accepted by %s, waiting for the result (Ctrl+C stops waiting, not the job)\n", peer.Hostname)

	resp, err := jobs.AwaitResult(ctx, peer, t.ID)
	if err != nil {
		if ctx.Err() != nil {
			err = errors.New("stopped waiting")
		}
		fmt.Fprintf(os.Stderr, "%v: job %s may still be running on %s\n", err, t.ID, peer.Hostname)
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

// what `edgegrid job send --dir ...` was asked to send
type jobArgs struct {
	dir  string   // the job folder on this machine
	kind string   // the job's name in history and logs
	run  []string // the command the other node runs, everything after --
}

// reads the arguments after `job send` for a job
//
//	--dir ./mnist-job -- python train.py --epochs 3        → dir ./mnist-job, kind mnist-job, run [python train.py --epochs 3]
//	--dir ./mnist-job --kind train-mnist -- python train.py → kind train-mnist
//	--dir ./mnist-job python train.py                       → the same as with --, since flags stop at the first word that isn't one
//	--dir ./mnist-job --                                    → "nothing to run after --"
//	--kind x -- python train.py                             → "--dir is required"
func parseJobArgs(args []string) (jobArgs, error) {
	fs := flag.NewFlagSet("job send", flag.ContinueOnError)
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
