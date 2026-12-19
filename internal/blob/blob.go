// Package blob moves large files between nodes in hashed chunks, without caring what's in them.
// the chunk hashes are built once from the file and sent before any chunk, so each chunk is checked against what was promised, not a hash sent with it
// why it's built this way: docs/blob-transfer.md
package blob

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/edgegrid/edgegrid/internal/acl"
	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/disk"
	"github.com/edgegrid/edgegrid/internal/node"
	"github.com/edgegrid/edgegrid/internal/profile"
)

// the file feature of one node: sending files, taking files peers send, and who may send them
type Files struct {
	node      *node.Node
	transfers registry
}

// sets up file sending on n and starts taking files peers send; call before n.Start
func New(n *node.Node) *Files {
	b := &Files{node: n}
	n.Handle(discovery.IntentBlob, b.receive)
	return b
}

// a file holding a byte count that replaces the default size limit, e.g. 1073741824 for 1 GiB
const maxBlobBytesFile = "max_blob_bytes"

// the biggest file a peer may send, 10 GB, a guess; max_blob_bytes overrides it
// big enough for a movie, small enough that one peer can't fill a disk
const defaultMaxBlobBytes int64 = 10 << 30

// the biggest file a peer may send this node, from max_blob_bytes or 10 GiB; jobs use it for each of their files too
func MaxFileBytes(dataDir string) int64 {
	var n int64
	if _, err := fmt.Sscanf(strings.TrimSpace(profile.LoadToken(dataDir, maxBlobBytesFile)), "%d", &n); err == nil && n > 0 {
		return n
	}
	return defaultMaxBlobBytes
}

// every saved file decision, peer ID to allowed, for the TUI
// a peer with no file is missing from the map, not false
//
//	map[string]bool{
//		"nPvV3wCNTRL": true,    // bravo, allowed
//		"nP3mR8CNTRL": false,   // old-laptop, blocked
//	}                         // alpha5-a720 has no file, so it isn't here and acl.default decides
func (b *Files) TrustedPeers() map[string]bool {
	out := map[string]bool{}
	for id, e := range acl.Files.Entries(b.node.DataDir()) {
		out[id] = e.Allow
	}
	return out
}

// saves whether a peer may send this node files; the hostname is only for display
func (b *Files) SetTrust(stableID, hostname string, allow bool) error {
	return acl.Files.Set(b.node.DataDir(), stableID, hostname, allow)
}

// decides whether to take a file a peer is offering: ACL, size limit, free space
// the error text goes to the sender, so it never shows local paths or settings
//
//	peer, file                                       answer
//	old-laptop, acl file says allow=false            "this node is not accepting files from you"
//	alpha5-a720, no acl file, no acl.default         "this node is not accepting files from you"
//	bravo allowed, 20000000000-byte file             "file is 20000000000 bytes; this node accepts at most 10737418240"
//	bravo allowed, 1 GiB file, 900 MiB free          "not enough free space on this node: need 1.2 GiB (…), have 900.0 MiB"
//	bravo allowed, report.pdf 10 MiB, plenty free    nil
func (b *Files) checkAccept(stableID, label string, m *Manifest) error {
	dataDir := b.node.DataDir()

	allowed, err := acl.Files.Allows(dataDir, stableID)
	if err != nil {
		log.Printf("blob: refusing %s: acl lookup for %q: %v", label, stableID, err)
	}
	if !allowed {
		log.Printf("blob: refused %s (%s) — allow them with 'a' on the Peers tab, or create %s",
			label, stableID, acl.Files.File(dataDir, stableID))
		return errors.New("this node is not accepting files from you")
	}

	if limit := MaxFileBytes(dataDir); m.Size > limit {
		log.Printf("blob: refused %s: %d bytes exceeds the %d-byte limit", label, m.Size, limit)
		return fmt.Errorf("file is %d bytes; this node accepts at most %d", m.Size, limit)
	}
	return b.checkSpace(label, m.Size)
}

// refuses a file that won't fit on the inbox's disk, so the sender hears why up front
// if free space can't be read the file is allowed, and no space is set aside
//
//	file 1 GiB,  free 900 MiB      → "not enough free space on this node: need 1.2 GiB (1.0 GiB plus 256.0 MiB spare), have 900.0 MiB"
//	file 1 GiB,  free 1.2 GiB      → refused too: it needs 1.25 GiB, the file plus 256 MiB
//	file 10 MiB, free 50 GiB       → nil
//	free space can't be read       → nil, and a log line says it wasn't checked
func (b *Files) checkSpace(label string, size int64) error {
	dir := filepath.Join(b.node.DataDir(), "inbox")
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

// total bytes sent and received, and the average speed
// a node with no database returns zeros, not an error
func (b *Files) HistoryTotals() (db.Totals, error) {
	if b.node.DB() == nil {
		return db.Totals{}, nil
	}
	return b.node.DB().Totals()
}

// the latest saved transfers, newest first
func (b *Files) RecentTransfers(limit int) ([]db.TransferSummary, error) {
	if b.node.DB() == nil {
		return nil, nil
	}
	return b.node.DB().RecentTransfers(limit)
}
