package db

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJobRoundTrip(t *testing.T) {
	s := openTest(t)
	if err := s.RecordJobStart(RoleReceived, "t1", "peer-a", "alpha", "hello"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Job(RoleReceived, "t1")
	if err != nil || r.Status != JobRunning || !r.FinishedAt.IsZero() {
		t.Fatalf("after start: %+v, %v", r, err)
	}

	if err := s.RecordJobFinish(RoleReceived, "t1", JobDone, []byte("hi\n"), "", nil); err != nil {
		t.Fatal(err)
	}
	r, _ = s.Job(RoleReceived, "t1")
	if r.Status != JobDone || string(r.Output) != "hi\n" || r.FinishedAt.IsZero() || r.Kind != "hello" || r.PeerHostname != "alpha" {
		t.Errorf("after finish: %+v", r)
	}
}

func TestSentAndReceivedRowsAreIndependent(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleSent, "t1", "peer-b", "bravo", "hello")
	s.RecordJobStart(RoleReceived, "t1", "peer-a", "alpha", "hello")
	s.RecordJobFinish(RoleSent, "t1", JobFailed, nil, "boom", nil)

	r, _ := s.Job(RoleReceived, "t1")
	if r.Status != JobRunning {
		t.Errorf("finishing the sent row touched the received row: %+v", r)
	}
}

func TestFailedJobDropsOutputAndKeepsError(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleReceived, "t1", "p", "h", "k")
	s.RecordJobFinish(RoleReceived, "t1", JobFailed, []byte("partial"), "exit 3", nil)
	r, _ := s.Job(RoleReceived, "t1")
	if r.Output != nil || r.Error != "exit 3" {
		t.Errorf("got %+v", r)
	}
}

func TestLongOutputKeepsItsLastPart(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleReceived, "t1", "p", "h", "k")
	// about 165 KB of per-batch lines, like 5 epochs of MNIST, then the line that matters
	var log bytes.Buffer
	for e := 1; e <= 5; e++ {
		for b := 1; b <= 938; b++ {
			fmt.Fprintf(&log, "epoch %d batch %d/938 loss 0.1234\n", e, b)
		}
	}
	log.WriteString("test accuracy 0.9871\n")
	s.RecordJobFinish(RoleReceived, "t1", JobDone, log.Bytes(), "", nil)

	r, _ := s.Job(RoleReceived, "t1")
	out := string(r.Output)
	if r.Status != JobDone || len(r.Output) > MaxJobOutput {
		t.Fatalf("status %s, %d bytes; want done within %d", r.Status, len(r.Output), MaxJobOutput)
	}
	if !strings.HasPrefix(out, outputCutNote+"epoch ") {
		t.Errorf("starts %q, want the note then a whole line", out[:min(len(out), 80)])
	}
	if !strings.HasSuffix(out, "epoch 5 batch 938/938 loss 0.1234\ntest accuracy 0.9871\n") {
		t.Errorf("ends %q, want the last lines kept", out[len(out)-60:])
	}

	s.RecordJobStart(RoleReceived, "t2", "p", "h", "k")
	s.RecordJobFinish(RoleReceived, "t2", JobDone, bytes.Repeat([]byte("x"), MaxJobOutput), "", nil)
	if r, _ := s.Job(RoleReceived, "t2"); r.Status != JobDone {
		t.Errorf("output exactly at the limit was rejected: %+v", r)
	}
}

// Asking for another peer's job must look the same as asking for nothing.
func TestReceivedJobForChecksTheDispatcher(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleReceived, "t1", "peer-a", "alpha", "k")

	if _, err := s.ReceivedJobFor("t1", "peer-a"); err != nil {
		t.Errorf("owner refused: %v", err)
	}
	if _, err := s.ReceivedJobFor("t1", "peer-evil"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("other peer got %v, want ErrJobNotFound", err)
	}
	if _, err := s.ReceivedJobFor("nope", "peer-a"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("missing id got %v, want ErrJobNotFound", err)
	}
}

func TestFinishUnknownJobIsAnError(t *testing.T) {
	s := openTest(t)
	if err := s.RecordJobFinish(RoleReceived, "ghost", JobDone, nil, "", nil); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("err = %v, want ErrJobNotFound", err)
	}
}

func TestDuplicateJobStartIsRejected(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleReceived, "t1", "p", "h", "k")
	if err := s.RecordJobStart(RoleReceived, "t1", "p", "h", "k"); err == nil {
		t.Error("same job recorded twice")
	}
}

func TestReconcileStaleJobs(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleReceived, "run", "p", "h", "k")
	s.RecordJobStart(RoleReceived, "fin", "p", "h", "k")
	s.RecordJobFinish(RoleReceived, "fin", JobDone, []byte("ok"), "", nil)

	if err := s.ReconcileStaleJobs(); err != nil {
		t.Fatal(err)
	}
	run, _ := s.Job(RoleReceived, "run")
	if run.Status != JobLost || run.Error != "node restarted" || run.FinishedAt.IsZero() {
		t.Errorf("running row: %+v", run)
	}
	if fin, _ := s.Job(RoleReceived, "fin"); fin.Status != JobDone {
		t.Errorf("finished row changed: %+v", fin)
	}
}

// A job sent to another node is still running there after this node restarts.
func TestReconcileLeavesSentJobsRunning(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleSent, "away", "p", "h", "k")

	if err := s.ReconcileStaleJobs(); err != nil {
		t.Fatal(err)
	}
	away, _ := s.Job(RoleSent, "away")
	if away.Status != JobRunning || away.Error != "" || !away.FinishedAt.IsZero() {
		t.Errorf("sent row was touched: %+v", away)
	}
}

func TestPruneJobsKeepsRunningAndRecent(t *testing.T) {
	s := openTest(t)
	for _, id := range []string{"old-done", "old-running", "new-done"} {
		s.RecordJobStart(RoleReceived, id, "p", "h", "k")
	}
	s.RecordJobFinish(RoleReceived, "old-done", JobDone, nil, "", nil)
	s.RecordJobFinish(RoleReceived, "new-done", JobDone, nil, "", nil)
	old := time.Now().Add(-10 * 24 * time.Hour).Unix()
	s.db.Exec(`UPDATE jobs SET started_at = ? WHERE job_id IN ('old-done', 'old-running')`, old)

	if _, err := s.PruneJobs(time.Now().Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Job(RoleReceived, "old-done"); !errors.Is(err, ErrJobNotFound) {
		t.Error("old finished row survived")
	}
	for _, id := range []string{"old-running", "new-done"} {
		if _, err := s.Job(RoleReceived, id); err != nil {
			t.Errorf("%s was pruned: %v", id, err)
		}
	}
}

// A real v1 file (transfers only, user_version 1) must upgrade in place.
func TestOpenUpgradesAV1Database(t *testing.T) {
	path := filepath.Join(t.TempDir(), "edgegrid.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(transfersSchema + `PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO transfers (direction, peer_id, peer_hostname, file_name, file_size, sha256, status, started_at)
		VALUES ('inbound', 'p', 'h', 'f', 1, '', 'done', 1)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	defer s.Close()

	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM transfers`).Scan(&n); err != nil || n != 1 {
		t.Errorf("transfers after upgrade: n=%d err=%v", n, err)
	}
	if err := s.RecordJobStart(RoleSent, "t", "p", "h", "k"); err != nil {
		t.Errorf("jobs table missing after upgrade: %v", err)
	}
}

func TestSentJobGetsAFirstCheckAndReceivedDoesNot(t *testing.T) {
	s := openTest(t)
	before := time.Now().Add(-time.Second)
	s.RecordJobStart(RoleSent, "out", "p", "h", "k")
	s.RecordJobStart(RoleReceived, "in", "p", "h", "k")

	out, _ := s.Job(RoleSent, "out")
	if out.Attempts != 0 || out.NextCheckAt.Before(before.Add(FirstCheckAfter)) || out.NextCheckAt.After(time.Now().Add(FirstCheckAfter)) {
		t.Errorf("sent row: attempts %d, next check %v, want 0 and about %v from now", out.Attempts, out.NextCheckAt, FirstCheckAfter)
	}
	if in, _ := s.Job(RoleReceived, "in"); !in.NextCheckAt.IsZero() {
		t.Errorf("received row has a next check: %v", in.NextCheckAt)
	}
}

func TestDueSentJobsListsOnlyRunningSentJobsThatAreDue(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleSent, "due", "p", "h", "k")
	s.RecordJobStart(RoleSent, "done", "p", "h", "k")
	s.RecordJobFinish(RoleSent, "done", JobDone, []byte("ok"), "", nil)
	s.RecordJobStart(RoleReceived, "in", "p", "h", "k")

	if due, _ := s.DueSentJobs(time.Now(), 10); len(due) != 0 {
		t.Errorf("before the first check: %d due, want 0", len(due))
	}
	due, err := s.DueSentJobs(time.Now().Add(FirstCheckAfter+time.Minute), 10)
	if err != nil || len(due) != 1 || due[0].JobID != "due" || due[0].PeerID != "p" {
		t.Errorf("after the first check: %+v, err %v, want only the running sent job", due, err)
	}
}

func TestDueSentJobsRespectsTheLimitAndMostOverdueFirst(t *testing.T) {
	s := openTest(t)
	later := time.Now().Add(FirstCheckAfter + time.Hour)
	for _, id := range []string{"a", "b", "c"} {
		s.RecordJobStart(RoleSent, id, "p", "h", "k")
	}
	// push "a" later so "b" and "c" are the most overdue
	if ok, _ := s.ClaimSentJob("a", later, later.Add(-30*time.Minute)); !ok {
		t.Fatal("claim a")
	}
	due, err := s.DueSentJobs(later, 2)
	if err != nil || len(due) != 2 {
		t.Fatalf("due = %+v, err %v, want 2", due, err)
	}
	for _, r := range due {
		if r.JobID == "a" {
			t.Errorf("the least overdue job was listed ahead of older ones: %+v", due)
		}
	}
}

func TestClaimSentJobOnlyOncePerDueCheck(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleSent, "t", "p", "h", "k")
	now := time.Now().Add(FirstCheckAfter + time.Minute)
	next := now.Add(20 * time.Minute)

	if ok, err := s.ClaimSentJob("t", now, next); !ok || err != nil {
		t.Fatalf("first claim: %v, %v", ok, err)
	}
	if ok, _ := s.ClaimSentJob("t", now, next); ok {
		t.Error("claimed twice for the same check")
	}
	if due, _ := s.DueSentJobs(now, 10); len(due) != 0 {
		t.Errorf("a claimed job is still listed as due: %+v", due)
	}
	r, _ := s.Job(RoleSent, "t")
	if r.Attempts != 1 || r.NextCheckAt.Unix() != next.Unix() {
		t.Errorf("after claim: attempts %d, next %v, want 1 and %v", r.Attempts, r.NextCheckAt, next)
	}
}

func TestClaimSentJobSkipsFinishedAndReceivedJobs(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleSent, "fin", "p", "h", "k")
	s.RecordJobFinish(RoleSent, "fin", JobDone, nil, "", nil)
	s.RecordJobStart(RoleReceived, "in", "p", "h", "k")
	now := time.Now().Add(FirstCheckAfter + time.Minute)

	for _, id := range []string{"fin", "in", "missing"} {
		if ok, err := s.ClaimSentJob(id, now, now.Add(time.Hour)); ok || err != nil {
			t.Errorf("%s: claimed = %v, err = %v, want false", id, ok, err)
		}
	}
}

func TestDoneJobKeepsItsFiles(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleReceived, "t1", "peer-a", "alpha", "train")
	files := []JobFile{
		{Name: "model.pt", Size: 4200000, SHA256: "9f2c"},
		{Name: "metrics.json", Size: 812, SHA256: "a1b0"},
	}
	if err := s.RecordJobFinish(RoleReceived, "t1", JobDone, []byte("loss 0.03\n"), "", files); err != nil {
		t.Fatal(err)
	}
	r, err := s.Job(RoleReceived, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != JobDone || string(r.Output) != "loss 0.03\n" || len(r.Files) != 2 || r.Files[0] != files[0] || r.Files[1] != files[1] {
		t.Errorf("got %+v", r)
	}

	// the same list comes back through the sender's query path too
	got, _ := s.ReceivedJobFor("t1", "peer-a")
	if len(got.Files) != 2 {
		t.Errorf("ReceivedJobFor files = %+v", got.Files)
	}
}

func TestJobWithoutFilesHasNilFiles(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleReceived, "t1", "peer-a", "alpha", "hello")
	s.RecordJobFinish(RoleReceived, "t1", JobDone, []byte("hi\n"), "", nil)
	if r, _ := s.Job(RoleReceived, "t1"); r.Files != nil {
		t.Errorf("files = %+v, want nil", r.Files)
	}
	if r, _ := s.Job(RoleReceived, "t1"); r.Status != JobDone {
		t.Errorf("status = %s", r.Status)
	}
}

func TestLongOutputKeepsTheFiles(t *testing.T) {
	s := openTest(t)
	s.RecordJobStart(RoleReceived, "t1", "peer-a", "alpha", "train")
	s.RecordJobFinish(RoleReceived, "t1", JobDone, bytes.Repeat([]byte("x"), MaxJobOutput+1), "",
		[]JobFile{{Name: "model.pt", Size: 1, SHA256: "aa"}})
	r, _ := s.Job(RoleReceived, "t1")
	if r.Status != JobDone || len(r.Files) != 1 {
		t.Errorf("got status %s files %+v, want done with model.pt", r.Status, r.Files)
	}
}

func TestFinishWithFilesOnMissingRow(t *testing.T) {
	s := openTest(t)
	if err := s.RecordJobFinish(RoleReceived, "ghost", JobDone, nil, "", []JobFile{{Name: "a"}}); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("err = %v, want ErrJobNotFound", err)
	}
}

func TestPruneJobsReturnsReceivedJobsWithFiles(t *testing.T) {
	s := openTest(t)
	model := []JobFile{{Name: "model.pt", Size: 1, SHA256: "aa"}}
	s.RecordJobStart(RoleReceived, "old-model", "p", "h", "train")
	s.RecordJobFinish(RoleReceived, "old-model", JobDone, nil, "", model)
	s.RecordJobStart(RoleReceived, "old-nofiles", "p", "h", "hello")
	s.RecordJobFinish(RoleReceived, "old-nofiles", JobDone, nil, "", nil)
	s.RecordJobStart(RoleSent, "old-sent", "p", "h", "train")
	s.RecordJobFinish(RoleSent, "old-sent", JobDone, nil, "", model)
	s.RecordJobStart(RoleReceived, "new-model", "p", "h", "train")
	s.RecordJobFinish(RoleReceived, "new-model", JobDone, nil, "", model)
	old := time.Now().Add(-8 * 24 * time.Hour).Unix()
	s.db.Exec(`UPDATE jobs SET started_at = ? WHERE job_id LIKE 'old-%'`, old)

	got, err := s.PruneJobs(time.Now().Add(-7 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "old-model" {
		t.Errorf("got %v, want [old-model]", got)
	}
	if _, err := s.Job(RoleSent, "old-sent"); !errors.Is(err, ErrJobNotFound) {
		t.Error("old sent row survived")
	}
	if _, err := s.Job(RoleReceived, "new-model"); err != nil {
		t.Errorf("new-model was pruned: %v", err)
	}
}

func TestRecentJobsListsBothRolesNewestFirst(t *testing.T) {
	s := openTest(t)
	if err := s.RecordJobStart(RoleSent, "old", "peer-b", "bravo", "hello"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordJobStart(RoleReceived, "mid", "peer-a", "alpha", "train"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordJobStart(RoleSent, "new", "peer-b", "bravo", "mnist-job"); err != nil {
		t.Fatal(err)
	}

	jobs, err := s.RecentJobs(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].JobID != "new" || jobs[1].JobID != "mid" || jobs[1].Role != RoleReceived {
		t.Errorf("got %+v, want new (sent) then mid (received)", jobs)
	}
}
