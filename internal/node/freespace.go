package node

import (
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/edgegrid/edgegrid/internal/disk"
)

// refuses a file that won't fit on the inbox's disk, so the sender hears why up front
// if free space can't be read the file is allowed, and no space is set aside
//
//	file 1 GiB,  free 900 MiB      → "not enough free space on this node: need 1.2 GiB (1.0 GiB plus 256.0 MiB spare), have 900.0 MiB"
//	file 1 GiB,  free 1.2 GiB      → refused too: it needs 1.25 GiB, the file plus 256 MiB
//	file 10 MiB, free 50 GiB       → nil
//	free space can't be read       → nil, and a log line says it wasn't checked
func (a *Node) checkSpace(label string, size int64) error {
	dir := filepath.Join(a.cfg.DataDir, "inbox")
	if err := os.MkdirAll(dir, 0o700); err != nil { // it may not exist yet
		log.Printf("blob: inbox %s: %v", dir, err)
		return errors.New("this node could not store the file")
	}

	// size is non-negative: Manifest.Validate ran first
	if err := disk.CheckRoom(dir, size); err != nil {
		log.Printf("blob: refused %s: %v", label, err)
		return err
	}
	return nil
}
