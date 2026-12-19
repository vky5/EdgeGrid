package node

import (
	"net"
	"strings"
	"testing"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job"
)

// asks for a result through the real handlePeer -> receiveResult path
func askResultThroughHandlePeer(t *testing.T, n *Node, stableID, jobID string) job.ResultResponse {
	t.Helper()
	asker, receiver := net.Pipe()
	defer asker.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		n.handlePeer(peerWho(stableID), discovery.Hello{NodeID: "x", Intent: discovery.IntentResult}, receiver)
	}()
	resp, err := job.AskResult(asker, jobID)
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

	resp := askResultThroughHandlePeer(t, n, "friend", id)
	if resp.Status != job.StatusDone {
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

	resp := askResultThroughHandlePeer(t, n, "friend", id)
	if resp.Status != job.StatusDone || string(resp.Output) != `{"x":1}` {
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
	if resp := askResultThroughHandlePeer(t, n, "friend", id); resp.Status != job.StatusRunning {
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

	resp := askResultThroughHandlePeer(t, n, "friend", id)
	if resp.Status != job.StatusFailed || !strings.Contains(resp.Error, "boom") {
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

	stranger := askResultThroughHandlePeer(t, n, "stranger", id)
	missing := askResultThroughHandlePeer(t, n, "friend", "00000000-0000-4000-8000-000000000000")
	want := job.ResultResponse{Status: job.StatusLost, Error: job.NoRecord}
	if stranger.Status != want.Status || stranger.Error != want.Error {
		t.Errorf("a stranger got %+v for a real job", stranger)
	}
	if missing.Status != want.Status || missing.Error != want.Error {
		t.Errorf("a missing id got %+v", missing)
	}
}

func TestResultWithNoDatabaseIsLost(t *testing.T) {
	n := nodeWithDir(t)
	if resp := askResultThroughHandlePeer(t, n, "friend", "00000000-0000-4000-8000-000000000000"); resp.Status != job.StatusLost {
		t.Errorf("resp = %+v, want lost", resp)
	}
}

func TestJobIsRefusedWhenResultsCannotBeRecorded(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")
	n.history = nil

	err := sendJobThroughHandlePeer(t, n, "friend", "noop")
	var refused *job.RefusedError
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

	rec, err := n.history.Job(db.RoleReceived, id)
	if err != nil || rec.Status != db.JobLost {
		t.Errorf("rec = %+v, err = %v, want lost", rec, err)
	}
	if resp := askResultThroughHandlePeer(t, n, "friend", id); resp.Status != job.StatusLost || resp.Error == "" {
		t.Errorf("dispatcher got %+v, want lost with a reason", resp)
	}
}
