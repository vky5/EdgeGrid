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
	"github.com/edgegrid/edgegrid/internal/task"
)

// offers a job to each peer in turn, then sends the wanted files from dir to the first that says yes
// it tries every peer it is given, online or not; callers drop offline ones first
// a broken upload isn't tried on the next peer; the job is recorded here as failed, since the peer has already dropped it
//
//	alpha5-a720 says busy, bravo says yes, all 7 files sent  → bravo, nil; a "sent" row is saved for bravo
//	bravo says yes, link drops during train-images           → bravo, "upload to bravo broke: …"; the sent row says failed
//	train.py was saved again after it was listed             → bravo, "upload to bravo broke: train.py changed after it was listed; send again"
//	both say no → discovery.Peer{}, and an error of one line per peer:
//		alpha5-a720: peer refused the transfer: this node is already running a task
//		bravo: peer refused the transfer: this node is not accepting jobs from you
//		no peer accepted the task
func (a *Node) DispatchJob(ctx context.Context, peers []discovery.Peer, t *task.Task, dir string) (discovery.Peer, error) {
	if !t.IsJob() {
		return discovery.Peer{}, errors.New("task: not a job, it has no command to run")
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

		if _, err := discovery.ExchangeAsDialer(conn, a.selfHello(discovery.IntentTask), 10*time.Second); err != nil {
			conn.Close()
			errs = append(errs, fmt.Errorf("%s: %w", peer.Hostname, err))
			continue
		}

		if err := task.Offer(conn, t); err != nil {
			conn.Close()
			errs = append(errs, fmt.Errorf("%s: %w", peer.Hostname, err))
			continue
		}

		a.recordSentTask(t, peer)
		if err := a.sendJobFiles(conn, t, dir, peer.Hostname); err != nil {
			conn.Close()
			a.recordSentFailed(t, "upload broke: "+err.Error())
			return peer, fmt.Errorf("upload to %s broke: %w", peer.Hostname, err)
		}
		conn.Close()
		return peer, nil // this peer accepted — dispatch is done
	}

	errs = append(errs, errors.New("no peer accepted the task"))
	return discovery.Peer{}, errors.Join(errs...)
}

// saves that the task was sent, so its result can be matched to it later
// without a database the task still runs, it just isn't tracked here
func (a *Node) recordSentTask(t *task.Task, peer discovery.Peer) {
	if a.history == nil {
		return
	}
	if err := a.history.RecordTaskStart(db.RoleSent, t.ID, peer.ID, peer.Hostname, t.Kind); err != nil {
		log.Printf("task: could not record dispatch of %q: %v", t.ID, err)
	}
}

// marks a sent task failed here without asking the peer, e.g. when its files never got there
func (a *Node) recordSentFailed(t *task.Task, errMsg string) {
	if a.history == nil {
		return
	}
	if err := a.history.RecordTaskFinish(db.RoleSent, t.ID, db.TaskFailed, nil, errMsg, nil); err != nil {
		log.Printf("task: could not record failed upload of %q: %v", t.ID, err)
	}
}
