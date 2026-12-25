package job

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/node"
)

// asks for a result through the real serve -> receiveResult path
func askResultThroughServe(t *testing.T, n *Runner, stableID, jobID string) wire.ResultResponse {
	t.Helper()
	asker, receiver := net.Pipe()
	defer asker.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(n, stableID, discovery.IntentResult, receiver)
	}()
	resp, err := wire.AskResult(asker, jobID)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestResultIsStoredAndServedToTheDispatcher(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "write")
	if err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	resp := askResultThroughServe(t, n, "friend", id)
	if resp.Status != wire.StatusDone {
		t.Fatalf("status = %q, want done (%+v)", resp.Status, resp)
	}
}

func TestResultCarriesTheProcessOutput(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "echo")
	if err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	resp := askResultThroughServe(t, n, "friend", id)
	if resp.Status != wire.StatusDone || string(resp.Output) != `{"x":1}` {
		t.Errorf("resp = %+v, want done with the input echoed back", resp)
	}
}

func TestResultIsRunningWhileTheJobRuns(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "sleep")
	if err != nil {
		t.Fatal(err)
	}
	if resp := askResultThroughServe(t, n, "friend", id); resp.Status != wire.StatusRunning {
		t.Errorf("status = %q, want running", resp.Status)
	}
}

func TestResultReportsAFailedRun(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "fail")
	if err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	resp := askResultThroughServe(t, n, "friend", id)
	if resp.Status != wire.StatusFailed || !strings.Contains(resp.Error, "boom") {
		t.Errorf("resp = %+v, want failed with stderr in the error", resp)
	}
}

// another peer asking about a real job must get the same answer as for an ID that doesn't exist
func TestResultIsHiddenFromAnyoneButTheDispatcher(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "noop")
	if err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	stranger := askResultThroughServe(t, n, "stranger", id)
	missing := askResultThroughServe(t, n, "friend", "00000000-0000-4000-8000-000000000000")
	want := wire.ResultResponse{Status: wire.StatusLost, Error: wire.NoRecord}
	if stranger.Status != want.Status || stranger.Error != want.Error {
		t.Errorf("a stranger got %+v for a real job", stranger)
	}
	if missing.Status != want.Status || missing.Error != want.Error {
		t.Errorf("a missing id got %+v", missing)
	}
}

func TestResultWithNoDatabaseIsLost(t *testing.T) {
	n := nodeWithDir(t)
	if resp := askResultThroughServe(t, n, "friend", "00000000-0000-4000-8000-000000000000"); resp.Status != wire.StatusLost {
		t.Errorf("resp = %+v, want lost", resp)
	}
}

func TestJobIsRefusedWhenResultsCannotBeRecorded(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")
	n.node = node.Local(n.node.DataDir(), nil)

	err := sendJobThroughServe(t, n, "friend", "noop")
	var refused *wire.RefusedError
	if !asRefused(err, &refused) || !strings.Contains(refused.Reason, "record results") {
		t.Fatalf("err = %v, want a can't-record refusal", err)
	}
	if !n.jobSlot.TryClaim() {
		t.Error("the refusal left the slot claimed")
	}
}

func TestShutdownMarksARunningJobLost(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "sleep")
	if err != nil {
		t.Fatal(err)
	}
	n.stopRuns()
	n.runs.Wait()

	rec, err := n.node.DB().Job(db.RoleReceived, id)
	if err != nil || rec.Status != db.JobLost {
		t.Errorf("rec = %+v, err = %v, want lost", rec, err)
	}
	if resp := askResultThroughServe(t, n, "friend", id); resp.Status != wire.StatusLost || resp.Error == "" {
		t.Errorf("dispatcher got %+v, want lost with a reason", resp)
	}
}

// asks until the answer carries a stage, or fails after 5s
func waitForStage(t *testing.T, n *Runner, jobID string) wire.ResultResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp := askResultThroughServe(t, n, "friend", jobID)
		if resp.Stage != "" || time.Now().After(deadline) {
			return resp
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestResultShowsTheStageWhileTheJobRuns(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	id, err := sendJobID(t, n, "friend", "sleep")
	if err != nil {
		t.Fatal(err)
	}
	resp := waitForStage(t, n, id)
	if resp.Status != wire.StatusRunning || resp.Stage != "running sh run.sh" {
		t.Errorf("resp = %+v, want running with stage \"running sh run.sh\"", resp)
	}
}
