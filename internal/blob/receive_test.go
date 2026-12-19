package blob

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/edgegrid/edgegrid/internal/acl"
	"github.com/edgegrid/edgegrid/internal/disk"
	"github.com/edgegrid/edgegrid/internal/node"
	"github.com/edgegrid/edgegrid/internal/profile"
)

func nodeWithDir(t *testing.T) *Files {
	t.Helper()
	// Policy tests shouldn't depend on how full the machine running them is.
	withFreeSpace(t, 1<<60)
	return New(node.Local(t.TempDir(), nil))
}

func manifestOf(size int64) *Manifest {
	return &Manifest{Size: size}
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
	_ = os.WriteFile(acl.Files.DefaultFile(n.node.DataDir()), []byte("allow"), 0o600)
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

	_ = profile.SaveToken(n.node.DataDir(), maxBlobBytesFile, "100")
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

// fakes the free-space lookup, and puts the real one back after the test
func withFreeSpace(t *testing.T, free uint64) {
	t.Helper()
	old := disk.FreeBytes
	disk.FreeBytes = func(string) (uint64, error) { return free, nil }
	t.Cleanup(func() { disk.FreeBytes = old })
}

func TestCheckAcceptRefusesAFileThatWontFit(t *testing.T) {
	n := nodeWithDir(t)
	_ = n.SetTrust("friend", "friend", true)

	withFreeSpace(t, 1<<30)                                     // 1 GiB free
	err := n.checkAccept("friend", "friend", manifestOf(2<<30)) // a 2 GiB file
	if err == nil {
		t.Fatal("a 2 GiB file was accepted with 1 GiB free")
	}
	// The sender sees this text, so it has to carry the numbers.
	for _, want := range []string{"not enough free space", "2.0 GiB", "1.0 GiB"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q is missing %q", err, want)
		}
	}
}

// Free space equal to file plus headroom is enough; one byte less isn't.
func TestCheckAcceptSpaceBoundary(t *testing.T) {
	n := nodeWithDir(t)
	_ = n.SetTrust("friend", "friend", true)
	const size = 1 << 30

	withFreeSpace(t, size+disk.Headroom)
	if err := n.checkAccept("friend", "friend", manifestOf(size)); err != nil {
		t.Errorf("a file that exactly fits was refused: %v", err)
	}

	withFreeSpace(t, size+disk.Headroom-1)
	if err := n.checkAccept("friend", "friend", manifestOf(size)); err == nil {
		t.Error("a file one byte short of fitting was accepted")
	}
}

// A failed lookup must not refuse every transfer.
func TestCheckSpaceAllowsTheTransferWhenFreeSpaceCantBeRead(t *testing.T) {
	n := nodeWithDir(t)
	_ = n.SetTrust("friend", "friend", true)

	old := disk.FreeBytes
	disk.FreeBytes = func(string) (uint64, error) { return 0, errors.New("statfs failed") }
	t.Cleanup(func() { disk.FreeBytes = old })

	if err := n.checkAccept("friend", "friend", manifestOf(1<<30)); err != nil {
		t.Errorf("a failed free-space lookup refused the transfer: %v", err)
	}
}

// sends a file through the real receive -> Receive path
// a broken accept callback, e.g. one that always says yes, would pass every other test
func sendThroughReceive(t *testing.T, n *Files, stableID string) (sendErr error) {
	t.Helper()

	src := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(src, []byte("the actual file bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := BuildManifest(src, "application/octet-stream", 8)
	if err != nil {
		t.Fatal(err)
	}

	sender, receiver := net.Pipe()
	defer sender.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		n.receive(node.From{StableID: stableID, Name: "peer"}, receiver)
		receiver.Close() // as node does once a handler returns
	}()

	sendErr = Send(sender, src, m, nil)
	<-done
	return sendErr
}

func TestReceiveRefusesAPeerWithNoACLEntry(t *testing.T) {
	n := nodeWithDir(t)

	err := sendThroughReceive(t, n, "stranger")
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Send error = %v, want the receiver's refusal", err)
	}

	if entries, _ := os.ReadDir(filepath.Join(n.node.DataDir(), "inbox")); len(entries) != 0 {
		t.Errorf("a refused transfer left %d file(s) in the inbox", len(entries))
	}
}

func TestReceiveAcceptsAllowedPeerAndKeepsItsFilename(t *testing.T) {
	n := nodeWithDir(t)
	if err := n.SetTrust("friend", "friend", true); err != nil {
		t.Fatal(err)
	}

	if err := sendThroughReceive(t, n, "friend"); err != nil {
		t.Fatalf("an allowed peer's transfer failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(n.node.DataDir(), "inbox", "movie.mkv"))
	if err != nil {
		t.Fatalf("file did not land under its own name: %v", err)
	}
	if string(got) != "the actual file bytes" {
		t.Errorf("received %q", got)
	}
}

// the manifest the TUI built is reused so the file isn't hashed twice, but only while it still matches the file
func TestManifestForReusesAValidManifestAndRebuildsAStaleOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	built, err := BuildManifest(path, "application/octet-stream", 0)
	if err != nil {
		t.Fatal(err)
	}

	got, err := manifestFor(path, built)
	if err != nil || got != built {
		t.Errorf("a manifest matching the file should be reused as-is (same pointer); got %p err=%v", got, err)
	}

	// The file grew after it was hashed: the old manifest is now wrong.
	if err := os.WriteFile(path, []byte("0123456789 and more"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, err := manifestFor(path, built)
	if err != nil {
		t.Fatal(err)
	}
	if fresh == built || fresh.Size != int64(len("0123456789 and more")) {
		t.Errorf("a stale manifest was reused: size=%d", fresh.Size)
	}

	// No manifest at all still works: it builds one.
	if m, err := manifestFor(path, nil); err != nil || m == nil {
		t.Errorf("manifestFor(nil) = %v, %v", m, err)
	}
}

func TestTransferSnapshotCarriesVerifying(t *testing.T) {
	var r registry
	tr := r.start(Inbound, "peer")
	tr.progressFunc()(Progress{ChunksDone: 3, ChunksTotal: 3, BytesDone: 30, BytesTotal: 30, Verifying: true})

	got := r.snapshot()
	if len(got) != 1 || !got[0].Progress.Verifying {
		t.Errorf("snapshot = %+v, want Verifying carried through", got)
	}
}

func TestRateMBps(t *testing.T) {
	if got := rateMBps(10<<20, 2*time.Second); got != 5 {
		t.Errorf("rateMBps = %v, want 5", got)
	}
	if got := rateMBps(1<<20, 0); got != 0 {
		t.Errorf("zero duration should give 0, got %v", got)
	}
}
