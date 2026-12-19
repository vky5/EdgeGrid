package node

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/edgegrid/edgegrid/internal/task"
)

// refuses a job whose files are too big in total, or won't fit on this node's disk with 256 MB to spare
// the cap is the same max_blob_bytes as for a single sent file, 10 GB unless set
// only the files sent are counted, not what the run writes later
//
//	7 files, 52.5 MiB in total, 2 GB free         → nil
//	7 files, 52.5 MiB in total, 200 MB free       → "not enough free space: need 308.5 MiB (files 52.5 MiB plus 256.0 MiB spare), have 200.0 MiB"
//	2 files, 8 GB + 4 GB                          → "job files are more than 10737418240 bytes in total; this node accepts at most 10737418240"
func (a *Node) checkJobSpace(label string, files []task.JobFile) error {
	limit := maxBlobBytes(a.cfg.DataDir)
	var total int64
	for _, f := range files {
		// compared before adding, so huge sizes from a peer can't wrap the total around
		if f.Size > limit-total {
			log.Printf("task: refused job from %s: files over the %d-byte limit", label, limit)
			return fmt.Errorf("job files are more than %d bytes in total; this node accepts at most %d", limit, limit)
		}
		total += f.Size
	}

	dir := filepath.Join(a.cfg.DataDir, taskRunsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("task: runs folder %s: %v", dir, err)
		return errors.New("this node could not store the job's files")
	}
	if err := checkFreeSpace(dir, total); err != nil {
		log.Printf("task: refused job from %s: %v", label, err)
		return err
	}
	return nil
}
