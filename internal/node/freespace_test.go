package node

import (
	"errors"
	"strings"
	"testing"

	"github.com/edgegrid/edgegrid/internal/disk"
)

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
