package node

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/edgegrid/edgegrid/internal/task"
)

func TestCheckJobAccept(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, n *Node)
		ok    bool
	}{
		{"no file, no default", func(*testing.T, *Node) {}, false},
		{"allowed", func(t *testing.T, n *Node) { mustSet(t, jobACL.set(n.cfg.DataDir, "peer1", "laptop", true)) }, true},
		{"blocked", func(t *testing.T, n *Node) { mustSet(t, jobACL.set(n.cfg.DataDir, "peer1", "laptop", false)) }, false},
		{"task trust doesn't count", func(t *testing.T, n *Node) { mustSet(t, n.SetTaskTrust("peer1", "laptop", true)) }, false},
		{"default allow", func(t *testing.T, n *Node) {
			mustSet(t, os.WriteFile(filepath.Join(n.cfg.DataDir, jobACLDefaultFile), []byte("allow\n"), 0o600))
		}, true},
		{"default allow, but this peer blocked", func(t *testing.T, n *Node) {
			mustSet(t, os.WriteFile(filepath.Join(n.cfg.DataDir, jobACLDefaultFile), []byte("allow\n"), 0o600))
			mustSet(t, jobACL.set(n.cfg.DataDir, "peer1", "laptop", false))
		}, false},
	}
	for _, c := range cases {
		n := nodeWithDir(t)
		c.setup(t, n)
		err := n.checkJobAccept("peer1", "laptop")
		if c.ok && err != nil {
			t.Errorf("%s: err = %v, want nil", c.name, err)
		}
		if !c.ok && (err == nil || err.Error() != "this node is not accepting jobs from you") {
			t.Errorf("%s: err = %v, want the jobs refusal", c.name, err)
		}
	}
}

func mustSet(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// offers a one-file job through the real handlePeer path and returns the receiver's answer
func offerJob(t *testing.T, n *Node, stableID, kind string) error {
	t.Helper()
	tk, err := task.New(kind, task.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	tk.Run = []string{"python", "train.py"}
	tk.Files = []task.JobFile{{Path: "train.py", Size: 12, SHA256: "caf026f25d7140209f98072605307a438914b9ce6f3c14b23d15d9667241de52"}}

	sender, receiver := net.Pipe()
	defer sender.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.handlePeer(peerWho(stableID), taskHello(), receiver)
	}()
	err = task.Offer(sender, tk)
	<-done
	return err
}

func TestJobFromAPeerTrustedOnlyForTasksIsRefused(t *testing.T) {
	n, _ := nodeForTasks(t)
	trust(t, n, "friend") // acl-tasks only

	err := offerJob(t, n, "friend", "noop")
	var refused *task.RefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "not accepting jobs from you") {
		t.Fatalf("err = %v, want the jobs refusal", err)
	}
}

// a job named like a tasks.json entry must never run that entry
func TestAllowedJobIsNotRunAsATasksJSONEntry(t *testing.T) {
	n, marker := nodeForTasks(t)
	mustSet(t, jobACL.set(n.cfg.DataDir, "friend", "friend", true))

	err := offerJob(t, n, "friend", "write") // "write" is a tasks.json kind in nodeForTasks
	if err == nil || !strings.Contains(err.Error(), "can't take jobs yet") {
		t.Fatalf("err = %v, want the not-yet refusal", err)
	}
	if !n.taskSlot.TryClaim() {
		t.Error("the slot was left claimed by a refused job")
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("the tasks.json entry ran for a job")
	}
}
