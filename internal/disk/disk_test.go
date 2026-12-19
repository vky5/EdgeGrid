package disk

import (
	"os"
	"testing"
)

// The real implementation for this OS, not the stub.
func TestFreeBytesReadsTheRealFilesystem(t *testing.T) {
	free, err := freeBytes(t.TempDir())
	if err != nil {
		t.Fatalf("freeBytes: %v", err)
	}
	if free == 0 {
		t.Error("freeBytes reported 0 for a directory we just created")
	}
}

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		n    uint64
		want string
	}{
		{512, "512 B"},
		{1 << 10, "1.0 KiB"},
		{256 << 20, "256.0 MiB"},
		{3 << 30, "3.0 GiB"},
	}
	for _, c := range cases {
		if got := FormatBytes(c.n); got != c.want {
			t.Errorf("FormatBytes(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestCheckRoom(t *testing.T) {
	old := FreeBytes
	t.Cleanup(func() { FreeBytes = old })
	FreeBytes = func(string) (uint64, error) { return 900 << 20, nil }
	if err := CheckRoom(t.TempDir(), 1<<30); err == nil || err.Error() != "not enough free space on this node: need 1.2 GiB (1.0 GiB plus 256.0 MiB spare), have 900.0 MiB" {
		t.Errorf("1 GiB into 900 MiB: %v", err)
	}
	if err := CheckRoom(t.TempDir(), (900<<20)-int64(Headroom)); err != nil {
		t.Errorf("exactly fits: %v", err)
	}
}

func TestHashFile(t *testing.T) {
	p := t.TempDir() + "/train.py"
	if err := os.WriteFile(p, []byte("print('hi')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	size, sha, err := HashFile(p)
	if err != nil || size != 12 || sha != "caf026f25d7140209f98072605307a438914b9ce6f3c14b23d15d9667241de52" {
		t.Errorf("HashFile = %d %s %v", size, sha, err)
	}
}
