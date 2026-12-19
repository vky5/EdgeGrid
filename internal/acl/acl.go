// Package acl keeps this node's per-peer allow/deny decisions, one small file per peer, one folder per kind of permission:
//
//	<DataDir>/acl/<StableID>        may send this node files
//	<DataDir>/acl-jobs/<StableID>   may run jobs here, i.e. run their own code
//
//	# ~/.edgegrid/primary/acl/nPvV3wCNTRL, the laptop, added after the office move
//	allow=true
//	hostname=alpha5-297b
//	decided=2026-09-20T01:12:00Z
//
// why one file per peer, and why key=value: docs/blob-transfer.md
// keyed by Tailscale's ID for the peer, never the ID the peer sends, or a peer could pick its own key
package acl

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/edgegrid/edgegrid/internal/profile"
)

// what a Tailscale peer ID looks like, e.g. nPvV3wCNTRL
// it becomes a filename, so anything else is refused
var stableIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// one peer's saved decision, from either the file or the job ACL
//
//	// ~/.edgegrid/primary/acl/nPvV3wCNTRL holds allow=true, hostname=bravo, decided=2026-11-20T09:15:00Z
//	Entry{StableID: "nPvV3wCNTRL", Allow: true, Hostname: "bravo", Decided: 2026-11-20 09:15 UTC}
//	// ~/.edgegrid/primary/acl/nP3mR8CNTRL holds allow=false, blocked with 'a' on the Peers tab
//	Entry{StableID: "nP3mR8CNTRL", Allow: false, Hostname: "old-laptop", Decided: 2026-11-19 22:10 UTC}
//	// a file saying allow=yes counts as deny: only the exact text "true" allows
//	Entry{StableID: "nT9wL4CNTRL", Allow: false}
type Entry struct {
	StableID string
	Allow    bool
	Hostname string
	Decided  time.Time
}

// one ACL folder with one file per peer, e.g. <DataDir>/acl/<id>, plus a default for peers with no file
// a peer counts as denied unless a file clearly says allow
type List struct {
	dir         string
	defaultFile string
}

// who may send this node files: acl/ and acl.default
var Files = List{dir: "acl", defaultFile: "acl.default"}

// who may run jobs here: acl-jobs/ and acl-jobs.default; trusting a peer with files says nothing about jobs
var Jobs = List{dir: "acl-jobs", defaultFile: "acl-jobs.default"}

// the file holding one peer's decision, e.g. ~/.edgegrid/primary/acl-jobs/nK7xQ2CNTRL; for log lines telling people what to create
func (k List) File(dataDir, stableID string) string {
	return filepath.Join(dataDir, k.dir, stableID)
}

// the file holding the rule for peers with no file of their own, e.g. ~/.edgegrid/primary/acl.default
func (k List) DefaultFile(dataDir string) string {
	return filepath.Join(dataDir, k.defaultFile)
}

// whether a peer is allowed: its own file if it has one, else the default
// a file that can't be read counts as deny, so a broken entry never becomes allow; the error says why
//
//	acl-jobs/nK7xQ2CNTRL says allow=true                   → true, nil
//	no file, acl-jobs.default says "allow"                 → true, nil
//	no file, acl-jobs.default missing or says "Allow"      → false, nil
//	acl-jobs/nK7xQ2CNTRL can't be read                     → false, the read error
func (k List) Allows(dataDir, stableID string) (bool, error) {
	entry, found, err := k.Lookup(dataDir, stableID)
	switch {
	case err != nil:
		return false, err
	case found:
		return entry.Allow, nil
	}
	return k.DefaultAllows(dataDir), nil
}

func (k List) path(dataDir, stableID string) (string, error) {
	if !stableIDPattern.MatchString(stableID) {
		return "", fmt.Errorf("acl: %q is not a valid stable id", stableID)
	}
	return filepath.Join(dataDir, k.dir, stableID), nil
}

// the saved decision for a peer, or ok=false if there is none and the default applies
func (k List) Lookup(dataDir, stableID string) (entry Entry, ok bool, err error) {
	path, err := k.path(dataDir, stableID)
	if err != nil {
		return Entry{}, false, err
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, err
	}
	defer f.Close()

	entry = Entry{StableID: stableID}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, v, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(key) {
		case "allow":
			entry.Allow = v == "true"
		case "hostname":
			entry.Hostname = v
		case "decided":
			entry.Decided, _ = time.Parse(time.RFC3339, v)
		}
	}
	// a file we can't read is an error, not "no entry", so a broken entry never becomes allow
	if err := sc.Err(); err != nil {
		return Entry{}, false, err
	}
	return entry, true, nil
}

// saves a decision, replacing any old one
// written to a temp file first, so a reader never sees half of it
func (k List) Set(dataDir, stableID, hostname string, allow bool) error {
	path, err := k.path(dataDir, stableID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	// a newline in the hostname could add a second key, e.g. allow=true
	hostname = strings.NewReplacer("\n", " ", "\r", " ").Replace(hostname)

	body := fmt.Sprintf("allow=%t\nhostname=%s\ndecided=%s\n",
		allow, hostname, time.Now().UTC().Format(time.RFC3339))

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// every saved decision, by peer ID
func (k List) Entries(dataDir string) map[string]Entry {
	out := map[string]Entry{}
	entries, err := os.ReadDir(filepath.Join(dataDir, k.dir))
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		if entry, ok, err := k.Lookup(dataDir, e.Name()); err == nil && ok {
			out[e.Name()] = entry
		}
	}
	return out
}

// the rule for peers with no file: only an exact "allow" allows
// so a misspelt or empty default file means deny
func (k List) DefaultAllows(dataDir string) bool {
	return strings.TrimSpace(profile.LoadToken(dataDir, k.defaultFile)) == "allow"
}
