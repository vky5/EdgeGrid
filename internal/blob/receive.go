package blob

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/node"
)

// saves a file a peer sends into the inbox, if this node allows it, e.g. ~/.edgegrid/<profile>/inbox/a.txt
// every check happens before the verdict, so a refusal reaches the sender as a reason, not a dropped connection
func (b *Files) receive(from node.From, conn net.Conn) {
	began := time.Now()
	if err := conn.SetDeadline(began.Add(verdictTimeout)); err != nil {
		log.Printf("blob: set deadline: %v", err)
		return
	}

	stableID, label := from.StableID, from.Name

	dir := filepath.Join(b.node.DataDir(), "inbox")
	var dest string
	var refused bool
	var historyID int64
	var haveHistory bool

	// ? This is the callback function responsible for checking the ACL
	accept := func(m *Manifest) (string, error) {
		historyID, haveHistory = recordTransferStart(b.node.DB(), db.Inbound, stableID, label, m.Name, m.Size)

		if err := b.checkAccept(stableID, label, m); err != nil {
			refused = true
			return "", err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			log.Printf("blob: inbox %s: %v", dir, err)
			return "", errors.New("this node could not store the file")
		}
		// the filename comes from the peer, so it only ever becomes one plain file name in the inbox
		p, err := reserveInboxFile(dir, SafeName(m.Name))
		if err != nil {
			log.Printf("blob: reserve in %s: %v", dir, err)
			return "", errors.New("this node could not store the file")
		}
		dest = p
		return p, nil
	}

	log.Printf("blob: inbound connection from %s", label)
	t := b.transfers.start(Inbound, label)

	// time the transfer and the final check separately, so a slow network can be told from a slow disk
	var verifyBegan time.Time
	report := t.progressFunc()
	progress := func(p Progress) {
		RefreshDeadline(conn, began, IdleTimeout, MaxTransferTime)
		if p.Verifying && verifyBegan.IsZero() {
			verifyBegan = time.Now()
		}
		report(p)
	}

	m, err := Receive(conn, accept, progress)
	b.transfers.finish(t, err)

	sha256 := ""
	if err == nil {
		sha256 = m.SHA256
	}
	recordTransferFinish(b.node.DB(), historyID, haveHistory, err, refused, sha256)

	if err != nil {
		log.Printf("blob: receive from %s failed: %v", label, err)
		if dest != "" {
			if rmErr := os.Remove(dest); rmErr != nil {
				log.Printf("blob: could not remove partial %s: %v", dest, rmErr)
			}
		}
		return
	}

	end := time.Now()
	if verifyBegan.IsZero() {
		verifyBegan = end
	}
	moved, verified := verifyBegan.Sub(began), end.Sub(verifyBegan)
	log.Printf("blob: received %q, %d bytes in %d chunks from %s -> %s (sha256 %s)",
		m.Name, m.Size, len(m.Chunks), label, dest, m.SHA256)
	log.Printf("blob: transfer took %s (%.1f MB/s), then verify+flush %s",
		moved.Round(time.Millisecond), rateMBps(m.Size, moved), verified.Round(time.Millisecond))
}

// makes an empty file in the inbox and returns its path, e.g. "a.txt" becomes "a (1).txt" if taken
// creating the file is the reservation, so two transfers with the same name never share a path
func reserveInboxFile(dir, name string) (string, error) {
	if name == "" {
		name = "blob"
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)

	for n := 0; n < 1000; n++ {
		candidate := name
		if n > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, n, ext)
		}
		path := filepath.Join(dir, candidate)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return path, nil
		}
		if !os.IsExist(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("too many files named %q in %s", name, dir)
}
