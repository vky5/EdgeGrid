package task

import (
	"fmt"
	"strings"

	"github.com/edgegrid/edgegrid/internal/blob"
)

// checks a file path sent with a job, before the receiver makes any folder or file for it
// paths always use "/", whatever OS the sender runs, and every part must be a plain, safe name
//
//	"train.py"                                → nil
//	"data/MNIST/raw/train-images-idx3-ubyte"  → nil
//	"../tsnet/tailscaled.state"               → error, would leave the job's folder
//	"/etc/passwd"                             → error, starts from the root
//	"data//x" or "data/"                      → error, empty part
//	".git/config" or "data/.env"              → error, hidden names are never sent
//	`data\x` or "C:/x"                        → error, Windows path characters
//	"data/nul.txt"                            → error, a device name on Windows
func CheckJobPath(path string) error {
	if path == "" {
		return fmt.Errorf("task: empty file path")
	}
	for part := range strings.SplitSeq(path, "/") {
		// SafeName changes anything risky, so a part that comes back different is refused
		if part == "" || blob.SafeName(part) != part {
			return fmt.Errorf("task: unsafe file path %q", path)
		}
	}
	return nil
}
