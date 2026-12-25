package job

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/node"
)

var fastPlan = pollPlan{first: time.Millisecond, max: 5 * time.Millisecond, silence: 2 * time.Second}

// a fake ask that returns each answer in turn, then repeats the last
func scripted(answers ...func() (wire.ResultResponse, error)) (func(context.Context) (wire.ResultResponse, error), *int) {
	calls := 0
	return func(context.Context) (wire.ResultResponse, error) {
		i := min(calls, len(answers)-1)
		calls++
		return answers[i]()
	}, &calls
}

func reply(s wire.ResultStatus, out string) func() (wire.ResultResponse, error) {
	return func() (wire.ResultResponse, error) {
		return wire.ResultResponse{Status: s, Output: []byte(out)}, nil
	}
}

func TestAwaitResultPollsUntilFinished(t *testing.T) {
	ask, calls := scripted(reply(wire.StatusRunning, ""), reply(wire.StatusRunning, ""), reply(wire.StatusDone, "42"))

	resp, err := awaitResult(context.Background(), fastPlan, ask, nil)
	if err != nil || resp.Status != wire.StatusDone || string(resp.Output) != "42" {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
	if *calls != 3 {
		t.Errorf("polled %d times, want 3", *calls)
	}
}

func TestAwaitResultRetriesAfterATransportError(t *testing.T) {
	down := func() (wire.ResultResponse, error) { return wire.ResultResponse{}, errors.New("peer offline") }
	ask, _ := scripted(down, down, reply(wire.StatusFailed, ""))

	resp, err := awaitResult(context.Background(), fastPlan, ask, nil)
	if err != nil || resp.Status != wire.StatusFailed {
		t.Fatalf("resp = %+v, err = %v, want the failed status after retries", resp, err)
	}
}

func TestAwaitResultStopsOnLost(t *testing.T) {
	ask, calls := scripted(reply(wire.StatusLost, ""))
	resp, err := awaitResult(context.Background(), fastPlan, ask, nil)
	if err != nil || resp.Status != wire.StatusLost || *calls != 1 {
		t.Errorf("resp = %+v, err = %v, calls = %d, want one poll", resp, err, *calls)
	}
}

// a job that runs longer than the silence limit is still waited for, as long as the peer answers
func TestAwaitResultKeepsWaitingWhileTheJobRuns(t *testing.T) {
	plan := fastPlan
	plan.silence = 30 * time.Millisecond
	start := time.Now()
	ask := func(context.Context) (wire.ResultResponse, error) {
		if time.Since(start) < 150*time.Millisecond {
			return wire.ResultResponse{Status: wire.StatusRunning}, nil
		}
		return wire.ResultResponse{Status: wire.StatusDone, Output: []byte("42")}, nil
	}

	resp, err := awaitResult(context.Background(), plan, ask, nil)
	if err != nil || resp.Status != wire.StatusDone {
		t.Fatalf("resp = %+v, err = %v, want done after outlasting the silence limit", resp, err)
	}
}

func TestAwaitResultTimeoutReportsTheLastTransportError(t *testing.T) {
	ask, _ := scripted(func() (wire.ResultResponse, error) { return wire.ResultResponse{}, errors.New("peer offline") })
	plan := fastPlan
	plan.silence = 50 * time.Millisecond

	_, err := awaitResult(context.Background(), plan, ask, nil)
	if !errors.Is(err, ErrAwaitTimeout) || !strings.Contains(err.Error(), "peer offline") {
		t.Errorf("err = %v, want a timeout that names the last error", err)
	}
}

// the silence limit counts from the last answer, not from the send
func TestAwaitResultSilenceCountsFromTheLastAnswer(t *testing.T) {
	plan := fastPlan
	plan.silence = 50 * time.Millisecond
	start := time.Now()
	var lastAnswer time.Time
	ask := func(context.Context) (wire.ResultResponse, error) {
		if time.Since(start) < 100*time.Millisecond {
			lastAnswer = time.Now()
			return wire.ResultResponse{Status: wire.StatusRunning}, nil
		}
		return wire.ResultResponse{}, errors.New("peer offline")
	}

	_, err := awaitResult(context.Background(), plan, ask, nil)
	if !errors.Is(err, ErrAwaitTimeout) {
		t.Fatalf("err = %v, want ErrAwaitTimeout", err)
	}
	if silent := time.Since(lastAnswer); silent < plan.silence {
		t.Errorf("gave up %v after the last answer, want at least %v", silent, plan.silence)
	}
	if lastAnswer.Sub(start) < 90*time.Millisecond {
		t.Errorf("last answer at %v, want the running answers to last about 100ms", lastAnswer.Sub(start))
	}
}

func TestAwaitResultReportsEachRunningAnswer(t *testing.T) {
	stage := func(name string, secs int) func() (wire.ResultResponse, error) {
		return func() (wire.ResultResponse, error) {
			return wire.ResultResponse{Status: wire.StatusRunning, Stage: name, StageSeconds: secs}, nil
		}
	}
	ask, _ := scripted(stage("setting up python 3.12", 0), stage("running python train.py", 2), reply(wire.StatusDone, ""))
	var got []string
	report := func(r wire.ResultResponse) { got = append(got, r.Stage) }

	if _, err := awaitResult(context.Background(), fastPlan, ask, report); err != nil {
		t.Fatal(err)
	}
	if want := []string{"setting up python 3.12", "running python train.py"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("reported %q, want %q", got, want)
	}
}

func TestAwaitResultStopsWhenTheCallerCancels(t *testing.T) {
	ask, _ := scripted(reply(wire.StatusRunning, ""))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()

	_, err := awaitResult(ctx, fastPlan, ask, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrAwaitTimeout) {
		t.Errorf("err = %v, want plain cancellation, not a timeout", err)
	}
}

func TestSentRowIsRecordedAndFinished(t *testing.T) {
	n := nodeWithStore(t)
	tk, _ := wire.New("hello", []string{"true"})
	n.recordSentJob(tk, discovery.Peer{ID: "peer-b", Hostname: "bravo"})

	rec, err := n.node.DB().Job(db.RoleSent, tk.ID)
	if err != nil || rec.Status != db.JobRunning || rec.PeerHostname != "bravo" || rec.Kind != "hello" {
		t.Fatalf("after dispatch: %+v, %v", rec, err)
	}

	n.recordSentResult(tk.ID, wire.ResultResponse{Status: wire.StatusDone, Output: []byte("hi")})
	rec, _ = n.node.DB().Job(db.RoleSent, tk.ID)
	if rec.Status != db.JobDone || string(rec.Output) != "hi" {
		t.Errorf("after result: %+v", rec)
	}
}

func TestLostResultKeepsTheReasonAndIsNotFailed(t *testing.T) {
	n := nodeWithStore(t)
	tk, _ := wire.New("hello", []string{"true"})
	n.recordSentJob(tk, discovery.Peer{ID: "p", Hostname: "h"})

	n.recordSentResult(tk.ID, wire.ResultResponse{Status: wire.StatusLost, Error: wire.NoRecord})
	rec, _ := n.node.DB().Job(db.RoleSent, tk.ID)
	if rec.Status != db.JobLost || rec.Error != wire.NoRecord {
		t.Errorf("rec = %+v, want lost with B's reason", rec)
	}
}

func TestSentRecordingWithoutAStoreIsANoop(t *testing.T) {
	n := nodeWithDir(t)
	tk, _ := wire.New("hello", []string{"true"})
	n.recordSentJob(tk, discovery.Peer{ID: "p"})
	n.recordSentResult(tk.ID, wire.ResultResponse{Status: wire.StatusDone})
}

// B runs "train" for the peer "alpha", which leaves model.pt in B's results folder
func trainedOnB(t *testing.T) (b *Runner, jobID string) {
	t.Helper()
	b, _ = nodeForJobs(t)
	trust(t, b, "alpha")
	id, err := sendJobID(t, b, "alpha", "train")
	if err != nil {
		t.Fatal(err)
	}
	b.runs.Wait()
	return b, id
}

// A, the sender, with its own data folder and a "sent" row for the job
func senderA(t *testing.T, jobID string) *Runner {
	t.Helper()
	a := nodeWithDir(t)
	store, err := db.Open(filepath.Join(a.node.DataDir(), "edgegrid.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	a.node = node.Local(a.node.DataDir(), store)
	if err := store.RecordJobStart(db.RoleSent, jobID, "bravo-id", "bravo", "train"); err != nil {
		t.Fatal(err)
	}
	return a
}

// A asks B through B's real handler, the way askResult does after dialing
func askB(t *testing.T, a, b *Runner, jobID string) (wire.ResultResponse, error) {
	t.Helper()
	asker, receiver := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(b, "alpha", discovery.IntentResult, receiver)
	}()
	resp, err := a.askOver(asker, jobID)
	asker.Close()
	<-done
	return resp, err
}

func TestSenderSavesTheFilesBeforeCallingItDone(t *testing.T) {
	b, id := trainedOnB(t)
	a := senderA(t, id)

	resp, err := askB(t, a, b, id)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != wire.StatusDone || len(resp.Files) != 1 {
		t.Fatalf("resp = %+v", resp)
	}
	got, err := os.ReadFile(filepath.Join(a.ResultsDir(id), "model.pt"))
	if err != nil || string(got) != "trained" {
		t.Fatalf("model.pt on A = %q, %v", got, err)
	}

	a.recordSentResult(id, resp)
	row, _ := a.node.DB().Job(db.RoleSent, id)
	if row.Status != db.JobDone || len(row.Files) != 1 || row.Files[0].Name != "model.pt" {
		t.Errorf("A's row = %+v, want done listing model.pt", row)
	}
}

func TestAskingAgainDoesNotDownloadAgain(t *testing.T) {
	b, id := trainedOnB(t)
	a := senderA(t, id)
	if _, err := askB(t, a, b, id); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.ResultsDir(id), "model.pt")
	before, _ := os.Stat(path)

	// if A wanted model.pt again, B would send it and A would replace the file
	if _, err := askB(t, a, b, id); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	// a fresh download is saved as a new file and renamed over the old one, so it wouldn't be the same file
	if !os.SameFile(before, after) {
		t.Error("model.pt was downloaded a second time")
	}
}

func TestTwoAsksDoNotFetchTheSameJobAtOnce(t *testing.T) {
	b, id := trainedOnB(t)
	a := senderA(t, id)
	a.fetching.Store(id, struct{}{}) // as if a background check were mid-download

	if _, err := askB(t, a, b, id); err == nil || !strings.Contains(err.Error(), "already being fetched") {
		t.Errorf("err = %v, want already being fetched", err)
	}
	if _, err := os.Stat(filepath.Join(a.ResultsDir(id), "model.pt")); !os.IsNotExist(err) {
		t.Error("a second fetch wrote model.pt")
	}
}

func TestNotEnoughSpaceIsAnErrorNotDone(t *testing.T) {
	b, id := trainedOnB(t)
	a := senderA(t, id)
	withFreeSpace(t, 100<<20) // under the 256 MB kept spare

	resp, err := askB(t, a, b, id)
	if err == nil || !strings.Contains(err.Error(), "not enough free space") {
		t.Fatalf("resp %+v, err %v; want a free space error", resp, err)
	}
	if resp.Status == wire.StatusDone {
		t.Error("answer counted as done without its files")
	}
	if row, _ := a.node.DB().Job(db.RoleSent, id); row.Status != db.JobRunning {
		t.Errorf("A's row = %s, want still running so it's asked again", row.Status)
	}
}

func TestDoneRunKeepsItsFilesAndListsThem(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "train")
	if err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	r, err := n.node.DB().Job(db.RoleReceived, id)
	if err != nil {
		t.Fatal(err)
	}
	// only model.pt: the folder and the link are skipped
	want := db.JobFile{
		Name:   "model.pt",
		Size:   7,
		SHA256: "33fbcd8470eae125a265eb3f4375137f38ea4dc42f75ac09594bfe1a1c951af6", // printf trained | sha256sum,
	}
	if r.Status != db.JobDone || string(r.Output) != "loss 0.03\n" || len(r.Files) != 1 || r.Files[0] != want {
		t.Fatalf("row = %+v", r)
	}
	dir, _ := resultsDirFor(n.node.DataDir(), id)
	b, err := os.ReadFile(filepath.Join(dir, "model.pt"))
	if err != nil || string(b) != "trained" {
		t.Errorf("model.pt = %q, %v; want it kept", b, err)
	}
}

func TestRunWithoutFilesLeavesNoFolder(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "echo")
	if err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	if r, _ := n.node.DB().Job(db.RoleReceived, id); r.Status != db.JobDone || r.Files != nil {
		t.Errorf("row = %+v, want done with no files", r)
	}
	dir, _ := resultsDirFor(n.node.DataDir(), id)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("results folder still there: %v", err)
	}
}

func TestFailedRunDropsItsFiles(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "crash")
	if err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	if r, _ := n.node.DB().Job(db.RoleReceived, id); r.Status != db.JobFailed || r.Files != nil {
		t.Errorf("row = %+v, want failed with no files", r)
	}
	dir, _ := resultsDirFor(n.node.DataDir(), id)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("half-written results folder still there: %v", err)
	}
}

func TestListResultFilesHashesEachFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello world\n"), 0o600)
	files, err := listResultFiles("t1", dir)
	if err != nil {
		t.Fatal(err)
	}
	// sha256 of "hello world\n", as printed by `printf 'hello world\n' | sha256sum`
	want := db.JobFile{Name: "a.txt", Size: 12, SHA256: "a948904f2f0f479b8f8197694b30184b0d2ed1c1cd2a1ec0fb85d299a192a447"}
	if len(files) != 1 || files[0] != want {
		t.Errorf("files = %+v, want [%+v]", files, want)
	}
}

func TestSenderFetchesTheFilesThroughServe(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")
	id, err := sendJobID(t, n, "friend", "train")
	if err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	asker, receiver := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(n, "friend", discovery.IntentResult, receiver)
	}()
	resp, err := wire.AskResult(asker, id)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != wire.StatusDone || len(resp.Files) != 1 || resp.Files[0].Name != "model.pt" {
		t.Fatalf("resp = %+v, want done listing model.pt", resp)
	}
	dest := t.TempDir()
	if err := wire.FetchResultFiles(asker, resp.Files, []string{"model.pt"}, dest, nil); err != nil {
		t.Fatal(err)
	}
	asker.Close()
	<-done

	b, err := os.ReadFile(filepath.Join(dest, "model.pt"))
	if err != nil || string(b) != "trained" {
		t.Errorf("fetched model.pt = %q, %v", b, err)
	}
}
