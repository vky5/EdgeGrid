package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"log"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/job"
)

// offers a job to each peer in turn, then sends the wanted files from dir to the first that says yes
// it tries every peer it is given, online or not; callers drop offline ones first
// a broken upload isn't tried on the next peer; the job is recorded here as failed, since the peer has already dropped it
//
//	alpha5-a720 says busy, bravo says yes, all 7 files sent  → bravo, nil; a "sent" row is saved for bravo
//	bravo says yes, link drops during train-images           → bravo, "upload to bravo broke: …"; the sent row says failed
//	train.py was saved again after it was listed             → bravo, "upload to bravo broke: train.py changed after it was listed; send again"
//	both say no → discovery.Peer{}, and an error of one line per peer:
//		alpha5-a720: peer refused the transfer: this node is already running a job
//		bravo: peer refused the transfer: this node is not accepting jobs from you
//		no peer accepted the job
func (a *Node) DispatchJob(ctx context.Context, peers []discovery.Peer, t *job.Job, dir string) (discovery.Peer, error) {
	if err := t.Validate(); err != nil {
		return discovery.Peer{}, err
	}
	var errs []error

	for _, peer := range peers {
		dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
		conn, err := a.Dial(dialCtx, "tcp", net.JoinHostPort(peer.IP.String(), strconv.Itoa(discovery.Port)))
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", peer.Hostname, err))
			continue
		}

		if _, err := discovery.ExchangeAsDialer(conn, a.selfHello(discovery.IntentJob), 10*time.Second); err != nil {
			conn.Close()
			errs = append(errs, fmt.Errorf("%s: %w", peer.Hostname, err))
			continue
		}

		if err := job.Offer(conn, t); err != nil {
			conn.Close()
			errs = append(errs, fmt.Errorf("%s: %w", peer.Hostname, err))
			continue
		}

		a.recordSentJob(t, peer)
		if err := a.sendJobFiles(conn, t, dir, peer.Hostname); err != nil {
			conn.Close()
			a.recordSentFailed(t, "upload broke: "+err.Error())
			return peer, fmt.Errorf("upload to %s broke: %w", peer.Hostname, err)
		}
		conn.Close()
		return peer, nil // this peer accepted — dispatch is done
	}

	errs = append(errs, errors.New("no peer accepted the job"))
	return discovery.Peer{}, errors.Join(errs...)
}

// saves that the job was sent, so its result can be matched to it later
// without a database the job still runs, it just isn't tracked here
func (a *Node) recordSentJob(t *job.Job, peer discovery.Peer) {
	if a.history == nil {
		return
	}
	if err := a.history.RecordJobStart(db.RoleSent, t.ID, peer.ID, peer.Hostname, t.Kind); err != nil {
		log.Printf("job: could not record dispatch of %q: %v", t.ID, err)
	}
}

// marks a sent job failed here without asking the peer, e.g. when its files never got there
func (a *Node) recordSentFailed(t *job.Job, errMsg string) {
	if a.history == nil {
		return
	}
	if err := a.history.RecordJobFinish(db.RoleSent, t.ID, db.JobFailed, nil, errMsg, nil); err != nil {
		log.Printf("job: could not record failed upload of %q: %v", t.ID, err)
	}
}
