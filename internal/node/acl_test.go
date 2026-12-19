package node

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/edgegrid/edgegrid/internal/acl"
	"github.com/edgegrid/edgegrid/internal/blob"
	"github.com/edgegrid/edgegrid/internal/profile"
)

func nodeWithDir(t *testing.T) *Node {
	t.Helper()
	// Policy tests shouldn't depend on how full the machine running them is.
	withFreeSpace(t, 1<<60)
	return &Node{cfg: &profile.Config{DataDir: t.TempDir()}}
}

func manifestOf(size int64) *blob.Manifest {
	return &blob.Manifest{Size: size}
}

func TestCheckAcceptDefaultsToDeny(t *testing.T) {
	n := nodeWithDir(t)
	if err := n.checkAccept("stranger", "stranger", manifestOf(10)); err == nil {
		t.Error("a peer with no entry was accepted under the default policy")
	}
}

func TestCheckAcceptHonoursEntries(t *testing.T) {
	n := nodeWithDir(t)
	_ = n.SetTrust("friend", "friend", true)
	_ = n.SetTrust("foe", "foe", false)

	if err := n.checkAccept("friend", "friend", manifestOf(10)); err != nil {
		t.Errorf("allowed peer refused: %v", err)
	}
	if err := n.checkAccept("foe", "foe", manifestOf(10)); err == nil {
		t.Error("blocked peer accepted")
	}
	// An explicit block beats a permissive default.
	_ = os.WriteFile(acl.Files.DefaultFile(n.cfg.DataDir), []byte("allow"), 0o600)
	if err := n.checkAccept("foe", "foe", manifestOf(10)); err == nil {
		t.Error("default=allow overrode an explicit block")
	}
	if err := n.checkAccept("unknown", "unknown", manifestOf(10)); err != nil {
		t.Errorf("default=allow refused an unknown peer: %v", err)
	}
}

func TestCheckAcceptEnforcesSizeCap(t *testing.T) {
	n := nodeWithDir(t)
	_ = n.SetTrust("friend", "friend", true)

	if err := n.checkAccept("friend", "friend", manifestOf(defaultMaxBlobBytes+1)); err == nil {
		t.Error("a blob over the default cap was accepted")
	}

	_ = profile.SaveToken(n.cfg.DataDir, maxBlobBytesFile, "100")
	if err := n.checkAccept("friend", "friend", manifestOf(101)); err == nil {
		t.Error("the per-profile cap override was ignored")
	}
	if err := n.checkAccept("friend", "friend", manifestOf(100)); err != nil {
		t.Errorf("a blob exactly at the cap was refused: %v", err)
	}
}

// a peer with no Tailscale ID can't have an entry, so it gets the default, deny
func TestCheckAcceptRefusesUnattestedPeer(t *testing.T) {
	n := nodeWithDir(t)
	if err := n.checkAccept("", "unknown", manifestOf(10)); err == nil {
		t.Error("a peer with no StableID was accepted")
	}
}

func TestReserveInboxFileNeverReusesAName(t *testing.T) {
	dir := t.TempDir()
	seen := map[string]bool{}
	for i := 0; i < 5; i++ {
		p, err := reserveInboxFile(dir, "movie.mkv")
		if err != nil {
			t.Fatal(err)
		}
		if seen[p] {
			t.Fatalf("path %q handed out twice", p)
		}
		seen[p] = true
	}
	if _, ok := seen[filepath.Join(dir, "movie (1).mkv")]; !ok {
		t.Errorf("collisions should become 'movie (1).mkv', got %v", seen)
	}
	if p, _ := reserveInboxFile(dir, ""); filepath.Base(p) != "blob" {
		t.Errorf("empty name should fall back to %q, got %q", "blob", p)
	}
}
