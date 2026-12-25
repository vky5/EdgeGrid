package job

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// an env this node can't set up is refused at the offer: nothing runs and the slot stays free
func TestHandlePeerRefusesAnEnvItCannotSetUp(t *testing.T) {
	cases := []struct {
		name string
		env  wire.Env
		want string
	}{
		{"unknown kind", wire.Env{Kind: "rust", Version: "1.80"}, `can't set up "rust" environments`},
		{"bad python version", wire.Env{Kind: "python", Version: "3"}, "not a version like 3.12"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, marker := nodeForJobs(t)
			trust(t, n, "friend")
			tk, src := testJob(t, n, "write")
			tk.Env = &c.env

			err := sendJob(t, n, "friend", tk, src, 0)
			var refused *wire.RefusedError
			if !errors.As(err, &refused) || !strings.Contains(refused.Reason, c.want) {
				t.Fatalf("err = %v, want a refusal saying %q", err, c.want)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the job ran after its env was refused")
			}
			if !n.jobSlot.TryClaim() {
				t.Error("a refused env left the slot claimed")
			}
		})
	}
}

// a python env job builds its env, then runs its command through uv
func TestPythonEnvJobRunsThroughUV(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake uv is a shell script")
	}
	n, marker := nodeForJobs(t)
	root := withFakeUV(t, fakeUV)
	trust(t, n, "friend")
	tk, src := testJob(t, n, "write")
	tk.Env = &wire.Env{Kind: "python", Version: "3.12"}

	if err := sendJob(t, n, "friend", tk, src, 0); err != nil {
		t.Fatalf("a python 3.12 env was refused: %v", err)
	}
	n.runs.Wait()

	if got, _ := os.ReadFile(marker); string(got) != "ran" {
		t.Errorf("the job's command didn't run through uv, marker = %q", got)
	}
	rec, err := n.node.DB().Job(db.RoleReceived, tk.ID)
	if err != nil || rec.Status != db.JobDone {
		t.Fatalf("job = %+v, %v; want done", rec, err)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "calls"))
	want := "run --no-project --python 3.12 -- python -c pass\nrun --no-project --python 3.12 -- sh run.sh\n"
	if string(calls) != want {
		t.Errorf("uv calls =\n%s\nwant the build, then the command:\n%s", calls, want)
	}
}

// a failed env build fails the job with uv's reason, and its command never runs
func TestPythonEnvBuildFailureFailsTheJob(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake uv is a shell script")
	}
	n, marker := nodeForJobs(t)
	withFakeUV(t, failingUV)
	trust(t, n, "friend")
	tk, src := testJob(t, n, "write")
	tk.Env = &wire.Env{Kind: "python", Version: "3.12"}

	if err := sendJob(t, n, "friend", tk, src, 0); err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()

	rec, err := n.node.DB().Job(db.RoleReceived, tk.ID)
	if err != nil || rec.Status != db.JobFailed || !strings.HasPrefix(rec.Error, "python env: ") || !strings.Contains(rec.Error, "torchh was not found") {
		t.Fatalf("job = %+v, %v; want failed with uv's reason", rec, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the job's command ran after its env failed to build")
	}
}

// shutting down mid-build stops the build, and the job counts as lost, like any run cut short
func TestShutdownDuringEnvBuildLosesTheJob(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake uv is a shell script")
	}
	n, marker := nodeForJobs(t)
	withFakeUV(t, "#!/bin/sh\nexec sleep 30\n")
	trust(t, n, "friend")
	tk, src := testJob(t, n, "write")
	tk.Env = &wire.Env{Kind: "python", Version: "3.12"}

	if err := sendJob(t, n, "friend", tk, src, 0); err != nil {
		t.Fatal(err)
	}
	n.stopRuns()
	n.runs.Wait() // returns well before 30s only if the build was killed

	rec, err := n.node.DB().Job(db.RoleReceived, tk.ID)
	if err != nil || rec.Status != db.JobLost {
		t.Fatalf("job = %+v, %v; want lost", rec, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the job's command ran after shutdown")
	}
}

// while uv builds the env, the sender is told so
func TestResultShowsTheSetupStageDuringEnvBuild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake uv is a shell script")
	}
	n, _ := nodeForJobs(t)
	withFakeUV(t, "#!/bin/sh\nexec sleep 30\n")
	trust(t, n, "friend")
	tk, src := testJob(t, n, "write")
	tk.Env = &wire.Env{Kind: "python", Version: "3.12"}

	if err := sendJob(t, n, "friend", tk, src, 0); err != nil {
		t.Fatal(err)
	}
	resp := waitForStage(t, n, tk.ID)
	n.stopRuns()
	n.runs.Wait() // before the fake uv's cleanup puts envRoot back, which the build still reads
	if resp.Status != wire.StatusRunning || resp.Stage != "setting up python 3.12" {
		t.Errorf("resp = %+v, want running with stage \"setting up python 3.12\"", resp)
	}
}
