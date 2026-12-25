package job

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/edgegrid/edgegrid/internal/job/wire"
)

func TestStageReportsNameAndSeconds(t *testing.T) {
	var s jobStage
	at := time.Date(2026, 12, 25, 19, 1, 40, 0, time.UTC)
	s.set("job-1", "setting up python 3.12", at)

	name, secs := s.get("job-1", at.Add(6*time.Minute+12*time.Second))
	if name != "setting up python 3.12" || secs != 372 {
		t.Errorf("got %q, %d; want setting up python 3.12, 372", name, secs)
	}
	if name, secs := s.get("job-2", at); name != "" || secs != 0 {
		t.Errorf("another job got %q, %d; want nothing", name, secs)
	}
}

func TestStageClearLeavesAnotherJobAlone(t *testing.T) {
	var s jobStage
	now := time.Now()
	s.set("job-2", "running sh run.sh", now)

	s.clear("job-1") // an older job finishing late must not wipe the new one
	if name, _ := s.get("job-2", now); name != "running sh run.sh" {
		t.Errorf("after clearing job-1, job-2's stage = %q", name)
	}
	s.clear("job-2")
	if name, _ := s.get("job-2", now); name != "" {
		t.Errorf("after clearing job-2, its stage = %q, want none", name)
	}
}

func TestStageCutsALongCommand(t *testing.T) {
	var s jobStage
	long := runStage([]string{"python", "train.py", "--note", strings.Repeat("é", 200)})
	s.set("job-1", long, time.Now())

	name, _ := s.get("job-1", time.Now())
	if n := utf8.RuneCountInString(name); n != maxStageLen || !strings.HasSuffix(name, " …") || !utf8.ValidString(name) {
		t.Errorf("stage = %q (%d letters), want %d letters ending in \" …\"", name, n, maxStageLen)
	}
}

func TestStageNames(t *testing.T) {
	if got := setupStage(&wire.Env{Kind: "python", Version: "3.12"}); got != "setting up python 3.12" {
		t.Errorf("setupStage = %q", got)
	}
	if got := runStage([]string{"python", "train.py", "--epochs", "3"}); got != "running python train.py --epochs 3" {
		t.Errorf("runStage = %q", got)
	}
}
