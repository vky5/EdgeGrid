package node

import (
	"errors"
	"log"

	"github.com/edgegrid/edgegrid/internal/acl"
)

// refuses a job from a peer the job ACL doesn't allow, with "this node is not accepting jobs from you"
//
//	acl-jobs/nK7xQ2CNTRL says allow=true                         → nil
//	acl/nK7xQ2CNTRL says allow=true, acl-jobs has no file        → refused; file trust doesn't count
//	no file, acl-jobs.default says "allow"                       → nil
//	no file, acl-jobs.default missing                            → refused
//	acl-jobs/nK7xQ2CNTRL can't be read                           → refused
func (a *Node) checkJobAccept(stableID, label string) error {
	dataDir := a.cfg.DataDir

	allowed, err := acl.Jobs.Allows(dataDir, stableID)
	if err != nil {
		log.Printf("job: refusing job from %s: acl lookup for %q: %v", label, stableID, err)
	}
	if !allowed {
		log.Printf("job: refused job from %s (%s) — a job runs their code here; to allow it, create %s with allow=true",
			label, stableID, acl.Jobs.File(dataDir, stableID))
		return errors.New("this node is not accepting jobs from you")
	}
	return nil
}
