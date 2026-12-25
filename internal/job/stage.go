package job

import (
	"strings"
	"sync"
	"time"

	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// the longest stage name sent to the asker, in letters; a long command is cut, e.g. "running python train.py --data …"
const maxStageLen = 120

// what the job this node is running is doing now, and since when
// kept only in memory, since no job survives a restart; one at a time, like the job slot
//
//	job 3f2b8c1e-…, "setting up python 3.12", since 19:01:40
//	job 3f2b8c1e-…, "running python train.py", since 19:09:12
//	no job running → empty
type jobStage struct {
	mu    sync.Mutex
	jobID string
	name  string
	since time.Time
}

// records that job jobID has moved on to the stage called name
func (s *jobStage) set(jobID, name string, now time.Time) {
	if r := []rune(name); len(r) > maxStageLen {
		name = string(r[:maxStageLen-2]) + " …" // cut by letters, not bytes, so no letter is split
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobID, s.name, s.since = jobID, name, now
}

// forgets the stage once job jobID is over; another job's stage is left alone
func (s *jobStage) clear(jobID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobID == jobID {
		s.jobID, s.name, s.since = "", "", time.Time{}
	}
}

// the stage of job jobID and how many whole seconds it has been in it
//
//	job 3f2b8c1e-… set to "setting up python 3.12" at 19:01:40, asked at 19:07:52 → "setting up python 3.12", 372
//	asked about another job, or nothing running                                 → "", 0
func (s *jobStage) get(jobID string, now time.Time) (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobID != jobID || s.jobID == "" {
		return "", 0
	}
	return s.name, int(now.Sub(s.since) / time.Second)
}

// the stage name while the env is built, e.g. "setting up python 3.12"
func setupStage(e *wire.Env) string {
	return "setting up " + e.Kind + " " + e.Version
}

// the stage name while the command runs, e.g. "running python train.py --epochs 3"
func runStage(run []string) string {
	return "running " + strings.Join(run, " ")
}
