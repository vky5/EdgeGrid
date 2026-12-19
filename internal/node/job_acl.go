package node

import (
	"errors"
	"log"
	"path/filepath"
)

// the folder that says which peers may send this node jobs, laid out like acl, e.g. <DataDir>/acl-jobs/<StableID>
// kept apart from acl-tasks: a task picks from this node's tasks.json, a job runs the sender's own code
const jobACLDir = "acl-jobs"

// the rule for peers with no file: "allow", or anything else, which means deny
const jobACLDefaultFile = "acl-jobs.default"

// who may send this node jobs
var jobACL = aclKind{
	dir:         jobACLDir,
	defaultFile: jobACLDefaultFile,
}

// refuses a job from a peer the job ACL doesn't allow, with "this node is not accepting jobs from you"
//
//	acl-jobs/nK7xQ2CNTRL says allow=true                         → nil
//	acl-tasks/nK7xQ2CNTRL says allow=true, acl-jobs has no file  → refused; running tasks.json entries isn't running any code
//	no file, acl-jobs.default says "allow"                       → nil
//	no file, acl-jobs.default missing                            → refused
//	acl-jobs/nK7xQ2CNTRL can't be read                           → refused
func (a *Node) checkJobAccept(stableID, label string) error {
	dataDir := a.cfg.DataDir

	allowed := jobACL.defaultAllows(dataDir)
	entry, found, err := jobACL.lookup(dataDir, stableID)
	switch {
	case err != nil:
		// a file we can't read counts as deny
		log.Printf("task: refusing job from %s: acl lookup for %q: %v", label, stableID, err)
		allowed = false
	case found:
		allowed = entry.Allow
	}
	if !allowed {
		log.Printf("task: refused job from %s (%s) — a job runs their code here; to allow it, create %s with allow=true",
			label, stableID, filepath.Join(dataDir, jobACLDir, stableID))
		return errors.New("this node is not accepting jobs from you")
	}
	return nil
}
