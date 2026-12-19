package node

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/edgegrid/edgegrid/internal/acl"
	"github.com/edgegrid/edgegrid/internal/blob"
	"github.com/edgegrid/edgegrid/internal/profile"
)

// a file holding a byte count that replaces the default size limit, e.g. 1073741824 for 1 GiB
const maxBlobBytesFile = "max_blob_bytes"

// the biggest file a peer may send, 10 GB, a guess; max_blob_bytes overrides it
// big enough for a movie, small enough that one peer can't fill a disk
const defaultMaxBlobBytes int64 = 10 << 30

func maxBlobBytes(dataDir string) int64 {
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
func (a *Node) TrustedPeers() map[string]bool {
	out := map[string]bool{}
	for id, e := range acl.Files.Entries(a.cfg.DataDir) {
		out[id] = e.Allow
	}
	return out
}

// saves whether a peer may send this node files; the hostname is only for display
func (a *Node) SetTrust(stableID, hostname string, allow bool) error {
	return acl.Files.Set(a.cfg.DataDir, stableID, hostname, allow)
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
func (a *Node) checkAccept(stableID, label string, m *blob.Manifest) error {
	dataDir := a.cfg.DataDir

	allowed, err := acl.Files.Allows(dataDir, stableID)
	if err != nil {
		log.Printf("blob: refusing %s: acl lookup for %q: %v", label, stableID, err)
	}
	if !allowed {
		log.Printf("blob: refused %s (%s) — allow them with 'a' on the Peers tab, or create %s",
			label, stableID, acl.Files.File(dataDir, stableID))
		return errors.New("this node is not accepting files from you")
	}

	if limit := maxBlobBytes(dataDir); m.Size > limit {
		log.Printf("blob: refused %s: %d bytes exceeds the %d-byte limit", label, m.Size, limit)
		return fmt.Errorf("file is %d bytes; this node accepts at most %d", m.Size, limit)
	}
	return a.checkSpace(label, m.Size)
}
