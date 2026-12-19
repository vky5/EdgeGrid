package node

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job"
)

func TestCheckWaitDoublesUpToADay(t *testing.T) {
	cases := map[int]time.Duration{
		-1:  10 * time.Minute,
		0:   10 * time.Minute,
		1:   20 * time.Minute,
		2:   40 * time.Minute,
		3:   80 * time.Minute,
		4:   160 * time.Minute,
		5:   320 * time.Minute,
		6:   640 * time.Minute,
		7:   21*time.Hour + 20*time.Minute,
		8:   24 * time.Hour,
		9:   24 * time.Hour,
		500: 24 * time.Hour, // a job checked daily for over a year
	}
	for attempts, want := range cases {
		if got := checkWait(attempts); got != want {
			t.Errorf("checkWait(%d) = %v, want %v", attempts, got, want)
		}
	}
}

func TestShouldGiveUpAfterSevenDays(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	cases := []struct {
		name    string
		started time.Time
		want    bool
	}{
		{"just sent", now, false},
		{"one minute short of 7 days", now.Add(-7*day + time.Minute), false},
		{"exactly 7 days", now.Add(-7 * day), true},
		{"8 days", now.Add(-8 * day), true},
		{"start time ahead of the clock", now.Add(time.Hour), false},
	}
	for _, c := range cases {
		if got := shouldGiveUp(c.started, now); got != c.want {
			t.Errorf("%s: shouldGiveUp = %v, want %v", c.name, got, c.want)
		}
	}
}

// the node that ran the job in these tests
var bravo = discovery.Peer{ID: "bravo-id", Hostname: "bravo", Online: true}

// records a job sent to bravo and returns its row, made age old, e.g. 8 days
func sentRow(t *testing.T, n *Node, age time.Duration) db.JobRecord {
	t.Helper()
	tk, _ := job.New("slow", []string{"true"})
	n.recordSentJob(tk, bravo)
	rec, err := n.history.Job(db.RoleSent, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.StartedAt = time.Now().Add(-age)
	return rec
}

// a fake ask that always gives resp and err, and counts its calls
func answers(resp job.ResultResponse, err error) (askFunc, *int) {
	calls := 0
	return func(context.Context, discovery.Peer, string) (job.ResultResponse, error) {
		calls++
		return resp, err
	}, &calls
}

// the sent row for rec as it is in the database now
func rowAfter(t *testing.T, n *Node, rec db.JobRecord) db.JobRecord {
	t.Helper()
	got, err := n.history.Job(db.RoleSent, rec.JobID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// one day, for ageing jobs
const day = 24 * time.Hour

// peer list with bravo online
var online = map[string]discovery.Peer{bravo.ID: bravo}

func TestCheckStoresAFinishedAnswer(t *testing.T) {
	cases := map[string]job.ResultResponse{
		"done":   {Status: job.StatusDone, Output: []byte("42")},
		"failed": {Status: job.StatusFailed, Error: "exit status 1"},
		"lost":   {Status: job.StatusLost, Error: job.NoRecord},
	}
	for name, resp := range cases {
		n := nodeWithStore(t)
		rec := sentRow(t, n, time.Hour)
		ask, _ := answers(resp, nil)
		n.checkSentJob(context.Background(), ask, rec, online, time.Now())

		got := rowAfter(t, n, rec)
		if string(got.Status) != string(resp.Status) || got.Error != resp.Error || string(got.Output) != string(resp.Output) {
			t.Errorf("%s: row = %+v, want %+v", name, got, resp)
		}
	}
}

func TestCheckLeavesARunningJobEvenWhenOld(t *testing.T) {
	n := nodeWithStore(t)
	rec := sentRow(t, n, 30*day)
	ask, _ := answers(job.ResultResponse{Status: job.StatusRunning}, nil)
	n.checkSentJob(context.Background(), ask, rec, online, time.Now())

	if got := rowAfter(t, n, rec); got.Status != db.JobRunning {
		t.Errorf("row = %+v, want still running: the other node is alive and working", got)
	}
}

func TestCheckUnreachableYoungJobWaitsForNextCheck(t *testing.T) {
	offline := bravo
	offline.Online = false
	cases := map[string]struct {
		peers   map[string]discovery.Peer
		askErr  error
		wantAsk bool
	}{
		"not on the network": {map[string]discovery.Peer{}, nil, false},
		"offline":            {map[string]discovery.Peer{bravo.ID: offline}, nil, false},
		"dial fails":         {online, errors.New("connection refused"), true},
	}
	for name, c := range cases {
		n := nodeWithStore(t)
		rec := sentRow(t, n, time.Hour)
		ask, calls := answers(job.ResultResponse{}, c.askErr)
		n.checkSentJob(context.Background(), ask, rec, c.peers, time.Now())

		if (*calls > 0) != c.wantAsk {
			t.Errorf("%s: asked %d times, want asked = %v", name, *calls, c.wantAsk)
		}
		if got := rowAfter(t, n, rec); got.Status != db.JobRunning {
			t.Errorf("%s: row = %+v, want still running", name, got)
		}
	}
}

func TestCheckGivesUpOnAnUnreachableOldJob(t *testing.T) {
	n := nodeWithStore(t)
	rec := sentRow(t, n, 8*day)
	ask, _ := answers(job.ResultResponse{}, errors.New("connection refused"))
	n.checkSentJob(context.Background(), ask, rec, online, time.Now())

	got := rowAfter(t, n, rec)
	if got.Status != db.JobLost || got.Error != "no answer from bravo" {
		t.Errorf("row = %+v, want lost: no answer from bravo", got)
	}
}

func TestCheckDuringShutdownNeverGivesUp(t *testing.T) {
	n := nodeWithStore(t)
	rec := sentRow(t, n, 8*day)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ask, _ := answers(job.ResultResponse{}, context.Canceled)
	n.checkSentJob(ctx, ask, rec, online, time.Now())

	if got := rowAfter(t, n, rec); got.Status != db.JobRunning {
		t.Errorf("row = %+v, want still running: this node stopping says nothing about bravo", got)
	}
}

// bravo shown offline but actually back, e.g. Tailscale a minute late to notice
func TestCheckDialsAnOfflinePeerBeforeGivingUp(t *testing.T) {
	offline := bravo
	offline.Online = false
	peers := map[string]discovery.Peer{bravo.ID: offline}

	n := nodeWithStore(t)
	rec := sentRow(t, n, 8*day)
	ask, calls := answers(job.ResultResponse{Status: job.StatusDone, Output: []byte("42")}, nil)
	n.checkSentJob(context.Background(), ask, rec, peers, time.Now())

	if got := rowAfter(t, n, rec); *calls != 1 || got.Status != db.JobDone || string(got.Output) != "42" {
		t.Errorf("asked %d times, row = %+v, want one dial and the result saved", *calls, got)
	}
}

// bravo offline and really gone: dialled once, then given up
func TestCheckGivesUpOnAnOfflinePeerThatDoesntAnswer(t *testing.T) {
	offline := bravo
	offline.Online = false
	peers := map[string]discovery.Peer{bravo.ID: offline}

	n := nodeWithStore(t)
	rec := sentRow(t, n, 8*day)
	ask, calls := answers(job.ResultResponse{}, errors.New("connection refused"))
	n.checkSentJob(context.Background(), ask, rec, peers, time.Now())

	if got := rowAfter(t, n, rec); *calls != 1 || got.Status != db.JobLost {
		t.Errorf("asked %d times, row = %+v, want one dial then lost", *calls, got)
	}
}
