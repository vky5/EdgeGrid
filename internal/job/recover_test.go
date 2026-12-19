package job

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// node with a database and run tracking, stopped after the test
func checkingNode(t *testing.T) *Runner {
	t.Helper()
	n := nodeWithStore(t)
	t.Cleanup(func() { n.stopRuns(); n.runs.Wait() })
	return n
}

// records count jobs sent to bravo and returns their IDs, e.g. 30 for the pool test
func sendJobs(t *testing.T, n *Runner, count int) []string {
	t.Helper()
	ids := make([]string, count)
	for i := range ids {
		tk, _ := wire.New("slow", []string{"true"})
		n.recordSentJob(tk, bravo)
		ids[i] = tk.ID
	}
	return ids
}

// peer list where bravo is online
func bravoOnline(context.Context) (map[string]discovery.Peer, error) { return online, nil }

// a time when every job sent just now is due, 11 min from now
func afterFirstCheck() time.Time { return time.Now().Add(db.FirstCheckAfter + time.Minute) }

func TestFeedClaimsEachDueJobOnceAndSetsItsNextCheck(t *testing.T) {
	n := checkingNode(t)
	ids := sendJobs(t, n, 3)
	now := afterFirstCheck()
	checks := make(chan dueCheck, 10)

	n.feedDueJobs(context.Background(), checks, bravoOnline, now)
	if len(checks) != 3 {
		t.Fatalf("first round handed out %d jobs, want 3", len(checks))
	}
	for range 3 {
		if c := <-checks; c.rec.Attempts != 1 || c.peers[bravo.ID].Hostname != "bravo" {
			t.Errorf("c = %+v, want attempt 1 with bravo in the peer list", c)
		}
	}
	for _, id := range ids {
		rec, _ := n.node.DB().Job(db.RoleSent, id)
		if want := now.Add(20 * time.Minute); rec.Attempts != 1 || rec.NextCheckAt.Unix() != want.Unix() {
			t.Errorf("row: attempts %d, next check %v, want 1 and %v", rec.Attempts, rec.NextCheckAt, want)
		}
	}

	n.feedDueJobs(context.Background(), checks, bravoOnline, now)
	if len(checks) != 0 {
		t.Errorf("same minute again handed out %d jobs, want 0", len(checks))
	}
}

func TestFeedSkipsTheRoundWithoutAPeerList(t *testing.T) {
	n := checkingNode(t)
	ids := sendJobs(t, n, 1)
	checks := make(chan dueCheck, 1)
	noList := func(context.Context) (map[string]discovery.Peer, error) {
		return nil, errors.New("tailscale not ready")
	}

	n.feedDueJobs(context.Background(), checks, noList, afterFirstCheck())
	if len(checks) != 0 {
		t.Error("handed out a job with no peer list")
	}
	if rec, _ := n.node.DB().Job(db.RoleSent, ids[0]); rec.Attempts != 0 {
		t.Errorf("claimed with no peer list: attempts %d", rec.Attempts)
	}
}

func TestChecksNeverRunMoreThanTheWorkerCount(t *testing.T) {
	n := checkingNode(t)
	ids := sendJobs(t, n, 30)

	var mu sync.Mutex
	inFlight, most := 0, 0
	asked := map[string]int{}
	var calls atomic.Int32
	ask := func(_ context.Context, _ discovery.Peer, id string) (wire.ResultResponse, error) {
		mu.Lock()
		inFlight++
		most = max(most, inFlight)
		asked[id]++
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		calls.Add(1)
		return wire.ResultResponse{Status: wire.StatusDone, Output: []byte("ok")}, nil
	}

	n.runJobChecks(context.Background(), 5, time.Hour, ask, bravoOnline, afterFirstCheck)

	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 30 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if most != 5 {
		t.Errorf("at most %d checks ran at once, want exactly 5", most)
	}
	for _, id := range ids {
		if asked[id] != 1 {
			t.Errorf("%s asked %d times, want 1", id, asked[id])
		}
	}
	waitForStatus(t, n, ids, db.JobDone)
}

func TestChecksStopWhenStartsContextEnds(t *testing.T) {
	n := checkingNode(t)
	ctx, cancel := context.WithCancel(context.Background())
	n.runJobChecks(ctx, 5, time.Hour, nil, bravoOnline, time.Now)
	cancel()

	done := make(chan struct{})
	go func() { n.runs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("feeder and workers still running after Start's context ended")
	}
}

// waits up to 5 s for every sent row to reach want, e.g. all done
func waitForStatus(t *testing.T, n *Runner, ids []string, want db.JobStatus) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for _, id := range ids {
		for {
			rec, _ := n.node.DB().Job(db.RoleSent, id)
			if rec.Status == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s is %s, want %s", id, rec.Status, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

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
func sentRow(t *testing.T, n *Runner, age time.Duration) db.JobRecord {
	t.Helper()
	tk, _ := wire.New("slow", []string{"true"})
	n.recordSentJob(tk, bravo)
	rec, err := n.node.DB().Job(db.RoleSent, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.StartedAt = time.Now().Add(-age)
	return rec
}

// a fake ask that always gives resp and err, and counts its calls
func answers(resp wire.ResultResponse, err error) (askFunc, *int) {
	calls := 0
	return func(context.Context, discovery.Peer, string) (wire.ResultResponse, error) {
		calls++
		return resp, err
	}, &calls
}

// the sent row for rec as it is in the database now
func rowAfter(t *testing.T, n *Runner, rec db.JobRecord) db.JobRecord {
	t.Helper()
	got, err := n.node.DB().Job(db.RoleSent, rec.JobID)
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
	cases := map[string]wire.ResultResponse{
		"done":   {Status: wire.StatusDone, Output: []byte("42")},
		"failed": {Status: wire.StatusFailed, Error: "exit status 1"},
		"lost":   {Status: wire.StatusLost, Error: wire.NoRecord},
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
	ask, _ := answers(wire.ResultResponse{Status: wire.StatusRunning}, nil)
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
		ask, calls := answers(wire.ResultResponse{}, c.askErr)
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
	ask, _ := answers(wire.ResultResponse{}, errors.New("connection refused"))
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
	ask, _ := answers(wire.ResultResponse{}, context.Canceled)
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
	ask, calls := answers(wire.ResultResponse{Status: wire.StatusDone, Output: []byte("42")}, nil)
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
	ask, calls := answers(wire.ResultResponse{}, errors.New("connection refused"))
	n.checkSentJob(context.Background(), ask, rec, peers, time.Now())

	if got := rowAfter(t, n, rec); *calls != 1 || got.Status != db.JobLost {
		t.Errorf("asked %d times, row = %+v, want one dial then lost", *calls, got)
	}
}
