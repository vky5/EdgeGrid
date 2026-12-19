package node

import (
	"net"
	"os"
	"testing"

	"github.com/edgegrid/edgegrid/internal/acl"
	"github.com/edgegrid/edgegrid/internal/job"
)

func TestCheckJobAccept(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, n *Node)
		ok    bool
	}{
		{"no file, no default", func(*testing.T, *Node) {}, false},
		{"allowed", func(t *testing.T, n *Node) { mustSet(t, acl.Jobs.Set(n.cfg.DataDir, "peer1", "laptop", true)) }, true},
		{"blocked", func(t *testing.T, n *Node) { mustSet(t, acl.Jobs.Set(n.cfg.DataDir, "peer1", "laptop", false)) }, false},
		{"file trust doesn't count", func(t *testing.T, n *Node) { mustSet(t, n.SetTrust("peer1", "laptop", true)) }, false},
		{"default allow", func(t *testing.T, n *Node) {
			mustSet(t, os.WriteFile(acl.Jobs.DefaultFile(n.cfg.DataDir), []byte("allow\n"), 0o600))
		}, true},
		{"default allow, but this peer blocked", func(t *testing.T, n *Node) {
			mustSet(t, os.WriteFile(acl.Jobs.DefaultFile(n.cfg.DataDir), []byte("allow\n"), 0o600))
			mustSet(t, acl.Jobs.Set(n.cfg.DataDir, "peer1", "laptop", false))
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
// if the receiver says yes, the sender hangs up without sending anything
func offerJob(t *testing.T, n *Node, stableID, kind string) error {
	t.Helper()
	tk, err := job.New(kind, []string{"true"})
	if err != nil {
		t.Fatal(err)
	}
	tk.Run = []string{"python", "train.py"}
	tk.Files = []job.File{{Path: "train.py", Size: 12, SHA256: "caf026f25d7140209f98072605307a438914b9ce6f3c14b23d15d9667241de52"}}

	sender, receiver := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.handlePeer(peerWho(stableID), jobHello(), receiver)
	}()
	err = job.Offer(sender, tk)
	sender.Close()
	<-done
	return err
}
