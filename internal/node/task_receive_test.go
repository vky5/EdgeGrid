package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/executor"
	"github.com/edgegrid/edgegrid/internal/task"
)

// a test node with what New sets up for jobs: an executor, a database and a run context
// marker is the file the "write" script writes its input to, so a test can prove a run happened
func nodeForTasks(t *testing.T) (n *Node, marker string) {
	t.Helper()
	n = nodeWithDir(t)
	marker = filepath.Join(n.cfg.DataDir, "marker")
	n.executor = executor.New(executor.Bare{})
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
		"write": "cat > " + filepath.Join(n.cfg.DataDir, "marker"),
		"echo":  "cat",
		"fail":  "echo boom >&2; exit 3",
		"sleep": "sleep 30",
		// leaves a model, a folder and a link in its results folder, like a training run might
		"train": `cd "$EDGEGRID_OUTPUT_DIR" && printf trained > model.pt && mkdir checkpoints && ln -s /etc/passwd passwd && echo loss 0.03`,
		// writes half a model, then crashes
		"crash": `printf half > "$EDGEGRID_OUTPUT_DIR/model.pt"; exit 1`,
	}[name]
}

// a one-file job that runs the named test script with input on stdin
func testJob(t *testing.T, n *Node, name string, input json.RawMessage) (*task.Task, string) {
	t.Helper()
	tk, src := senderJob(t, name, map[string]string{"run.sh": testScript(n, name)})
	tk.Run = []string{"sh", "run.sh"}
	tk.Input = input
	return tk, src
}

// sends a job through the real handlePeer -> receiveTask -> takeJob path, files and all
func sendTaskThroughHandlePeer(t *testing.T, n *Node, stableID, name string, input json.RawMessage) error {
	t.Helper()
	_, err := sendTaskID(t, n, stableID, name, input)
	return err
}

// same, but also returns the job's ID
func sendTaskID(t *testing.T, n *Node, stableID, name string, input json.RawMessage) (string, error) {
	t.Helper()
	tk, src := testJob(t, n, name, input)
	return tk.ID, sendJob(t, n, stableID, tk, src, 0)
}

func peerWho(stableID string) *apitype.WhoIsResponse {
	return &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: tailcfg.StableNodeID(stableID), ComputedName: "peer"}}
}

func taskHello() discovery.Hello {
	return discovery.Hello{NodeID: "claimed-id", Intent: discovery.IntentTask}
}

func trust(t *testing.T, n *Node, stableID string) {
	t.Helper()
	if err := jobACL.set(n.cfg.DataDir, stableID, stableID, true); err != nil {
		t.Fatal(err)
	}
}

func TestHandlePeerRefusesATaskWithNoACLEntry(t *testing.T) {
	n, _ := nodeForTasks(t)

	err := sendTaskThroughHandlePeer(t, n, "stranger", "noop", nil)
	var refused *task.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Offer error = %v, want the receiver's refusal", err)
	}
}

func TestHandlePeerRunsATaskForAnAllowedPeer(t *testing.T) {
	n, _ := nodeForTasks(t)
	trust(t, n, "friend")

	if err := sendTaskThroughHandlePeer(t, n, "friend", "noop", nil); err != nil {
		t.Fatalf("an allowed peer's task was refused: %v", err)
	}
}

// who counts for the job ACL is who Tailscale says, not who the hello claims
func TestHandlePeerIgnoresTheClaimedNodeIDForTasks(t *testing.T) {
	n, _ := nodeForTasks(t)
	trust(t, n, "claimed-id")

	err := sendTaskThroughHandlePeer(t, n, "stranger", "noop", nil) // hello says claimed-id, WhoIs says stranger
	var refused *task.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Offer error = %v, want a refusal: the claimed NodeID was trusted", err)
	}
}

// a task with no command, as an older "task send hello" sends, is refused before the verdict
func TestHandlePeerRefusesATaskWithoutACommand(t *testing.T) {
	n, _ := nodeForTasks(t)
	trust(t, n, "friend")
	hello, err := task.New("hello", task.Requirements{})
	if err != nil {
		t.Fatal(err)
	}

	sender, receiver := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.handlePeer(peerWho("friend"), taskHello(), receiver)
	}()
	err = task.Offer(sender, hello)
	sender.Close()
	<-done

	var refused *task.RefusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "only runs jobs") {
		t.Fatalf("Offer error = %v, want the jobs-only refusal", err)
	}
	if !n.taskSlot.TryClaim() {
		t.Error("a task without a command left the slot claimed")
	}
}

// Input travels from the sender's job all the way to the process's stdin.
func TestHandlePeerRunsTheTaskWithItsInput(t *testing.T) {
	n, marker := nodeForTasks(t)
	trust(t, n, "friend")

	if err := sendTaskThroughHandlePeer(t, n, "friend", "write", json.RawMessage(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("the task never ran: %v", err)
	}
	if string(got) != `{"x":1}` {
		t.Errorf("run saw input %q, want %q", got, `{"x":1}`)
	}
}

// the slot is freed when the run ends, not when the connection closes
// so a second task is taken once the first run is done
func TestHandlePeerReleasesTheTaskSlotAfterTheRun(t *testing.T) {
	n, _ := nodeForTasks(t)
	trust(t, n, "friend")

	if err := sendTaskThroughHandlePeer(t, n, "friend", "noop", nil); err != nil {
		t.Fatalf("first task failed: %v", err)
	}
	n.runs.Wait()
	if err := sendTaskThroughHandlePeer(t, n, "friend", "noop", nil); err != nil {
		t.Fatalf("second task after the first finished was refused: %v", err)
	}
}

// while a run is going the slot stays taken, even after the connection has closed
func TestHandlePeerRefusesATaskWhileAnotherIsRunning(t *testing.T) {
	n, _ := nodeForTasks(t)
	trust(t, n, "friend")

	if err := sendTaskThroughHandlePeer(t, n, "friend", "sleep", nil); err != nil {
		t.Fatalf("first task failed: %v", err)
	}
	err := sendTaskThroughHandlePeer(t, n, "friend", "noop", nil)
	var refused *task.RefusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "already running") {
		t.Fatalf("Offer error = %v, want a busy refusal", err)
	}
}

// if the verdict can't be written because the sender hung up, the slot must not stay taken forever
func TestHandlePeerFreesTheSlotWhenTheVerdictCannotBeSent(t *testing.T) {
	n, _ := nodeForTasks(t)
	trust(t, n, "friend")

	tk, _ := testJob(t, n, "noop", nil)
	sender, receiver := net.Pipe()

	done := make(chan struct{})
	go func() {
		defer close(done)
		n.handlePeer(peerWho("friend"), taskHello(), receiver)
	}()

	if err := task.WriteTask(sender, tk); err != nil {
		t.Fatal(err)
	}
	sender.Close() // hang up before reading the verdict
	<-done

	if !n.taskSlot.TryClaim() {
		t.Error("slot still claimed after the verdict write failed")
	}
	if rec, err := n.history.Task(db.RoleReceived, tk.ID); err != nil || rec.Status != db.TaskFailed {
		t.Errorf("row = %+v, err = %v, want failed: the task never ran", rec, err)
	}
}

// Close cancels a running task instead of waiting out its full duration.
func TestCloseStopsARunningTask(t *testing.T) {
	n, _ := nodeForTasks(t)
	trust(t, n, "friend")

	if err := sendTaskThroughHandlePeer(t, n, "friend", "sleep", nil); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	n.Close()
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("Close took %v, want it to cancel the 30s task", took)
	}
	if !n.taskSlot.TryClaim() {
		t.Error("slot still claimed after Close stopped the task")
	}
}

func asRefused(err error, target **task.RefusedError) bool { return errors.As(err, target) }
