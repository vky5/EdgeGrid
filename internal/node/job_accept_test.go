package node

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/edgegrid/edgegrid/internal/acl"
	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job"
)

// a test node with what New sets up for jobs: a database and a run context
// marker is the file the "write" script writes "ran" to, so a test can prove a run happened
func nodeForJobs(t *testing.T) (n *Node, marker string) {
	t.Helper()
	n = nodeWithDir(t)
	marker = filepath.Join(n.cfg.DataDir, "marker")
	store, err := db.Open(filepath.Join(n.cfg.DataDir, historyFile))
	if err != nil {
		t.Fatal(err)
	}
	n.history = store
	t.Cleanup(func() { store.Close() }) // runs last: the run cleanup below finishes writes first
	n.runCtx, n.stopRuns = context.WithCancel(context.Background())
	t.Cleanup(func() {
		n.stopRuns()
		n.runs.Wait()
	})
	return n, marker
}

// the shell script each test job runs, by name; the job sends it as run.sh and runs "sh run.sh"
func testScript(n *Node, name string) string {
	return map[string]string{
		"noop":  "true",
		"write": "printf ran > " + filepath.Join(n.cfg.DataDir, "marker"),
		"echo":  `printf '{"x":1}'`,
		"fail":  "echo boom >&2; exit 3",
		"sleep": "sleep 30",
		// leaves a model, a folder and a link in its results folder, like a training run might
		"train": `cd "$EDGEGRID_OUTPUT_DIR" && printf trained > model.pt && mkdir checkpoints && ln -s /etc/passwd passwd && echo loss 0.03`,
		// writes half a model, then crashes
		"crash": `printf half > "$EDGEGRID_OUTPUT_DIR/model.pt"; exit 1`,
	}[name]
}

// a one-file job that runs the named test script
func testJob(t *testing.T, n *Node, name string) (*job.Job, string) {
	t.Helper()
	tk, src := senderJob(t, name, map[string]string{"run.sh": testScript(n, name)})
	tk.Run = []string{"sh", "run.sh"}
	return tk, src
}

// sends a job through the real handlePeer -> receiveJob -> takeJob path, files and all
func sendJobThroughHandlePeer(t *testing.T, n *Node, stableID, name string) error {
	t.Helper()
	_, err := sendJobID(t, n, stableID, name)
	return err
}

// same, but also returns the job's ID
func sendJobID(t *testing.T, n *Node, stableID, name string) (string, error) {
	t.Helper()
	tk, src := testJob(t, n, name)
	return tk.ID, sendJob(t, n, stableID, tk, src, 0)
}

func peerWho(stableID string) *apitype.WhoIsResponse {
	return &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: tailcfg.StableNodeID(stableID), ComputedName: "peer"}}
}

func jobHello() discovery.Hello {
	return discovery.Hello{NodeID: "claimed-id", Intent: discovery.IntentJob}
}

func trust(t *testing.T, n *Node, stableID string) {
	t.Helper()
	if err := acl.Jobs.Set(n.cfg.DataDir, stableID, stableID, true); err != nil {
		t.Fatal(err)
	}
}

func TestHandlePeerRefusesAJobWithNoACLEntry(t *testing.T) {
	n, _ := nodeForJobs(t)

	err := sendJobThroughHandlePeer(t, n, "stranger", "noop")
	var refused *job.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Offer error = %v, want the receiver's refusal", err)
	}
}

func TestHandlePeerRunsAJobForAnAllowedPeer(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	if err := sendJobThroughHandlePeer(t, n, "friend", "noop"); err != nil {
		t.Fatalf("an allowed peer's job was refused: %v", err)
	}
}

// who counts for the job ACL is who Tailscale says, not who the hello claims
func TestHandlePeerIgnoresTheClaimedNodeIDForJobs(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "claimed-id")

	err := sendJobThroughHandlePeer(t, n, "stranger", "noop") // hello says claimed-id, WhoIs says stranger
	var refused *job.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Offer error = %v, want a refusal: the claimed NodeID was trusted", err)
	}
}

// a job with no command is refused before the verdict, and before accept claims the slot
func TestHandlePeerRefusesAJobWithoutACommand(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")
	hello := &job.Job{ID: "3f2b8c1e-9a4d-4c71-b2e5-7d1f0a6c9e38", Kind: "hello"}
	var err error

	sender, receiver := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.handlePeer(peerWho("friend"), jobHello(), receiver)
	}()
	err = job.WriteJob(sender, hello)
	if err == nil {
		err = job.ReadVerdict(sender)
	}
	sender.Close()
	<-done

	var refused *job.RefusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "run is empty") {
		t.Fatalf("err = %v, want the run-is-empty refusal", err)
	}
	if !n.jobSlot.TryClaim() {
		t.Error("a job without a command left the slot claimed")
	}
}

// the job's own script really runs on the receiver
func TestHandlePeerRunsTheJob(t *testing.T) {
	n, marker := nodeForJobs(t)
	trust(t, n, "friend")

	if err := sendJobThroughHandlePeer(t, n, "friend", "write"); err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("the job never ran: %v", err)
	}
	if string(got) != "ran" {
		t.Errorf("marker = %q, want ran", got)
	}
}

// the slot is freed when the run ends, not when the connection closes
// so a second job is taken once the first run is done
func TestHandlePeerReleasesTheJobSlotAfterTheRun(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	if err := sendJobThroughHandlePeer(t, n, "friend", "noop"); err != nil {
		t.Fatalf("first job failed: %v", err)
	}
	n.runs.Wait()
	if err := sendJobThroughHandlePeer(t, n, "friend", "noop"); err != nil {
		t.Fatalf("second job after the first finished was refused: %v", err)
	}
}

// while a run is going the slot stays taken, even after the connection has closed
func TestHandlePeerRefusesAJobWhileAnotherIsRunning(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	if err := sendJobThroughHandlePeer(t, n, "friend", "sleep"); err != nil {
		t.Fatalf("first job failed: %v", err)
	}
	err := sendJobThroughHandlePeer(t, n, "friend", "noop")
	var refused *job.RefusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "already running") {
		t.Fatalf("Offer error = %v, want a busy refusal", err)
	}
}

// if the verdict can't be written because the sender hung up, the slot must not stay taken forever
func TestHandlePeerFreesTheSlotWhenTheVerdictCannotBeSent(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	tk, _ := testJob(t, n, "noop")
	sender, receiver := net.Pipe()

	done := make(chan struct{})
	go func() {
		defer close(done)
		n.handlePeer(peerWho("friend"), jobHello(), receiver)
	}()

	if err := job.WriteJob(sender, tk); err != nil {
		t.Fatal(err)
	}
	sender.Close() // hang up before reading the verdict
	<-done

	if !n.jobSlot.TryClaim() {
		t.Error("slot still claimed after the verdict write failed")
	}
	if rec, err := n.history.Job(db.RoleReceived, tk.ID); err != nil || rec.Status != db.JobFailed {
		t.Errorf("row = %+v, err = %v, want failed: the job never ran", rec, err)
	}
}

// Close cancels a running job instead of waiting out its full duration.
func TestCloseStopsARunningJob(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")

	if err := sendJobThroughHandlePeer(t, n, "friend", "sleep"); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	n.Close()
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("Close took %v, want it to cancel the 30s job", took)
	}
	if !n.jobSlot.TryClaim() {
		t.Error("slot still claimed after Close stopped the job")
	}
}

func asRefused(err error, target **job.RefusedError) bool { return errors.As(err, target) }
