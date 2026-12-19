// Package disk is the small file-system help every feature shares: free space, file hashes and readable sizes.
package disk

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)

// free space to keep spare on top of what is being written, 256 MB (a guess)
const Headroom uint64 = 256 << 20

// reads free disk space in bytes; tests swap it to fake a full disk
var FreeBytes = freeBytes

// refuses size bytes that won't fit in dir with Headroom to spare, so the other side hears why up front
// if free space can't be read the write is allowed, and a log line says it wasn't checked
//
//	size 1 GiB,  free 900 MiB     → "not enough free space on this node: need 1.2 GiB (1.0 GiB plus 256.0 MiB spare), have 900.0 MiB"
//	size 1 GiB,  free 1.2 GiB     → refused too: it needs 1.25 GiB
//	size 10 MiB, free 50 GiB      → nil
//	free space can't be read      → nil
func CheckRoom(dir string, size int64) error {
	free, err := FreeBytes(dir)
	if err != nil {
		log.Printf("disk: could not read free space in %s, not checking: %v", dir, err)
		return nil
	}
	if need := uint64(size) + Headroom; free < need {
		return fmt.Errorf("not enough free space on this node: need %s (%s plus %s spare), have %s",
			FormatBytes(need), FormatBytes(uint64(size)), FormatBytes(Headroom), FormatBytes(free))
	}
	return nil
}

// a byte count for people, e.g. 1536 gives "1.5 KiB" and 52428800 gives "50.0 MiB"
func FormatBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// reads a file once for its size and sha256, e.g. model.pt → 229937, "6addc67b…"
func HashFile(path string) (size int64, sha string, err error) {
	fh, err := os.Open(path)
	if err != nil {
		return 0, "", fmt.Errorf("hash %s: %w", filepath.Base(path), err)
	}
	defer fh.Close()
	h := sha256.New()
	n, err := io.Copy(h, fh)
	if err != nil {
		return 0, "", fmt.Errorf("hash %s: %w", filepath.Base(path), err)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
