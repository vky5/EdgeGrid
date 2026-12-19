package acl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestACLRoundTrip(t *testing.T) {
	dir := t.TempDir()

	if _, ok, err := Files.Lookup(dir, "nPvV3wCNTRL"); ok || err != nil {
		t.Fatalf("empty ACL: ok=%v err=%v, want no entry and no error", ok, err)
	}

	if err := Files.Set(dir, "nPvV3wCNTRL", "alpha5-297b", true); err != nil {
		t.Fatal(err)
	}
	e, ok, err := Files.Lookup(dir, "nPvV3wCNTRL")
	if err != nil || !ok {
		t.Fatalf("lookup after set: ok=%v err=%v", ok, err)
	}
	if !e.Allow || e.Hostname != "alpha5-297b" || e.Decided.IsZero() {
		t.Errorf("entry = %+v", e)
	}

	// Flipping replaces, it doesn't append.
	if err := Files.Set(dir, "nPvV3wCNTRL", "alpha5-297b", false); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := Files.Lookup(dir, "nPvV3wCNTRL"); e.Allow {
		t.Error("entry still allowed after being blocked")
	}
}

// the peer ID becomes a filename, so anything not shaped like one must be refused
func TestACLRejectsPathLikeStableIDs(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"", "../escape", "a/b", `a\b`, "..", "id with space", strings.Repeat("a", 65)} {
		if err := Files.Set(dir, id, "x", true); err == nil {
			t.Errorf("Set accepted %q", id)
		}
		if _, _, err := Files.Lookup(dir, id); err == nil {
			t.Errorf("Lookup accepted %q", id)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "escape")); err == nil {
		t.Error("a traversal id wrote outside the acl directory")
	}
}

// A hostname with a newline must not be able to add a second key to the
// file, e.g. flipping allow.
func TestACLHostnameCannotInjectKeys(t *testing.T) {
	dir := t.TempDir()
	if err := Files.Set(dir, "peer1", "evil\nallow=true", false); err != nil {
		t.Fatal(err)
	}
	e, _, _ := Files.Lookup(dir, "peer1")
	if e.Allow {
		t.Error("newline in hostname injected allow=true")
	}
}

func TestACLListSkipsTempFiles(t *testing.T) {
	dir := t.TempDir()
	_ = Files.Set(dir, "peer1", "one", true)
	_ = Files.Set(dir, "peer2", "two", false)
	_ = os.WriteFile(filepath.Join(dir, "acl", "peer3.tmp"), []byte("allow=true\n"), 0o600)

	got := Files.Entries(dir)
	if len(got) != 2 || !got["peer1"].Allow || got["peer2"].Allow {
		t.Errorf("Entries = %+v", got)
	}
}

// a garbled default file must mean deny, not allow
func TestACLDefaultFailsClosed(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"", "ALLOW!", "yes", "true", "  "} {
		_ = os.WriteFile(Files.DefaultFile(dir), []byte(v), 0o600)
		if Files.DefaultAllows(dir) {
			t.Errorf("default file %q was read as allow", v)
		}
	}
	_ = os.WriteFile(Files.DefaultFile(dir), []byte("allow\n"), 0o600)
	if !Files.DefaultAllows(dir) {
		t.Error(`"allow\n" should allow`)
	}
}
