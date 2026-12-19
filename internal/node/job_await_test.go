package node

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job"
)

var fastPlan = pollPlan{first: time.Millisecond, max: 5 * time.Millisecond, giveUp: 2 * time.Second}

// a fake ask that returns each answer in turn, then repeats the last
func scripted(answers ...func() (job.ResultResponse, error)) (func(context.Context) (job.ResultResponse, error), *int) {
	calls := 0
	return func(context.Context) (job.ResultResponse, error) {
		i := min(calls, len(answers)-1)
		calls++
		return answers[i]()
	}, &calls
}

func reply(s job.ResultStatus, out string) func() (job.ResultResponse, error) {
	return func() (job.ResultResponse, error) {
		return job.ResultResponse{Status: s, Output: []byte(out)}, nil
	}
}

func TestAwaitResultPollsUntilFinished(t *testing.T) {
	ask, calls := scripted(reply(job.StatusRunning, ""), reply(job.StatusRunning, ""), reply(job.StatusDone, "42"))

	resp, err := awaitResult(context.Background(), fastPlan, ask)
	if err != nil || resp.Status != job.StatusDone || string(resp.Output) != "42" {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
	if *calls != 3 {
		t.Errorf("polled %d times, want 3", *calls)
	}
}

func TestAwaitResultRetriesAfterATransportError(t *testing.T) {
	down := func() (job.ResultResponse, error) { return job.ResultResponse{}, errors.New("peer offline") }
	ask, _ := scripted(down, down, reply(job.StatusFailed, ""))

	resp, err := awaitResult(context.Background(), fastPlan, ask)
	if err != nil || resp.Status != job.StatusFailed {
		t.Fatalf("resp = %+v, err = %v, want the failed status after retries", resp, err)
	}
}

func TestAwaitResultStopsOnLost(t *testing.T) {
	ask, calls := scripted(reply(job.StatusLost, ""))
	resp, err := awaitResult(context.Background(), fastPlan, ask)
	if err != nil || resp.Status != job.StatusLost || *calls != 1 {
		t.Errorf("resp = %+v, err = %v, calls = %d, want one poll", resp, err, *calls)
	}
}

func TestAwaitResultGivesUpWhileStillRunning(t *testing.T) {
	ask, _ := scripted(reply(job.StatusRunning, ""))
	plan := fastPlan
	plan.giveUp = 50 * time.Millisecond

	_, err := awaitResult(context.Background(), plan, ask)
	if !errors.Is(err, ErrAwaitTimeout) {
		t.Errorf("err = %v, want ErrAwaitTimeout", err)
	}
}

func TestAwaitResultTimeoutReportsTheLastTransportError(t *testing.T) {
	ask, _ := scripted(func() (job.ResultResponse, error) { return job.ResultResponse{}, errors.New("peer offline") })
	plan := fastPlan
	plan.giveUp = 50 * time.Millisecond

	_, err := awaitResult(context.Background(), plan, ask)
	if !errors.Is(err, ErrAwaitTimeout) || err.Error() == ErrAwaitTimeout.Error() {
		t.Errorf("err = %v, want a timeout that names the last error", err)
	}
}

func TestAwaitResultStopsWhenTheCallerCancels(t *testing.T) {
	ask, _ := scripted(reply(job.StatusRunning, ""))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()

	_, err := awaitResult(ctx, fastPlan, ask)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrAwaitTimeout) {
		t.Errorf("err = %v, want plain cancellation, not a timeout", err)
	}
}

func nodeWithStore(t *testing.T) *Node {
	t.Helper()
	n := nodeWithDir(t)
	s, err := db.Open(filepath.Join(n.cfg.DataDir, historyFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	n.history = s
	return n
}

func TestSentRowIsRecordedAndFinished(t *testing.T) {
	n := nodeWithStore(t)
	tk, _ := job.New("hello", []string{"true"})
	n.recordSentJob(tk, discovery.Peer{ID: "peer-b", Hostname: "bravo"})

	rec, err := n.history.Job(db.RoleSent, tk.ID)
	if err != nil || rec.Status != db.JobRunning || rec.PeerHostname != "bravo" || rec.Kind != "hello" {
		t.Fatalf("after dispatch: %+v, %v", rec, err)
	}

	n.recordSentResult(tk.ID, job.ResultResponse{Status: job.StatusDone, Output: []byte("hi")})
	rec, _ = n.history.Job(db.RoleSent, tk.ID)
	if rec.Status != db.JobDone || string(rec.Output) != "hi" {
		t.Errorf("after result: %+v", rec)
	}
}

func TestLostResultKeepsTheReasonAndIsNotFailed(t *testing.T) {
	n := nodeWithStore(t)
	tk, _ := job.New("hello", []string{"true"})
	n.recordSentJob(tk, discovery.Peer{ID: "p", Hostname: "h"})

	n.recordSentResult(tk.ID, job.ResultResponse{Status: job.StatusLost, Error: job.NoRecord})
	rec, _ := n.history.Job(db.RoleSent, tk.ID)
	if rec.Status != db.JobLost || rec.Error != job.NoRecord {
		t.Errorf("rec = %+v, want lost with B's reason", rec)
	}
}

func TestSentRecordingWithoutAStoreIsANoop(t *testing.T) {
	n := nodeWithDir(t)
	tk, _ := job.New("hello", []string{"true"})
	n.recordSentJob(tk, discovery.Peer{ID: "p"})
	n.recordSentResult(tk.ID, job.ResultResponse{Status: job.StatusDone})
}
