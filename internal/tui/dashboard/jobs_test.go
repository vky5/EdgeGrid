package dashboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/job/wire"
)

func TestSplitCommand(t *testing.T) {
	cases := []struct {
		line, want, err string
	}{
		{"python train.py --epochs 10", "python|train.py|--epochs|10", ""},
		{`python train.py --name "my run"`, "python|train.py|--name|my run", ""},
		{`python train.py --name 'it''s'`, "python|train.py|--name|its", ""},
		{"python train.py | tee log.txt", "", "no shell"},
		{"python a.py && python b.py", "", "no shell"},
		{"python train.py > out.txt", "", "no shell"},
		{`python train.py --name "my run`, "", "unclosed quote"},
		{"   ", "", "type the command"},
	}
	for _, c := range cases {
		words, err := splitCommand(c.line)
		switch {
		case c.err != "":
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("splitCommand(%q) err = %v, want %q", c.line, err, c.err)
			}
		case err != nil || strings.Join(words, "|") != c.want:
			t.Errorf("splitCommand(%q) = %q, %v; want %q", c.line, words, err, c.want)
		}
	}
}

func TestCleanFolderPath(t *testing.T) {
	home, _ := os.UserHomeDir()
	cases := map[string]string{
		"'/home/me/my job'":        "/home/me/my job",
		"file:///home/me/my%20job": "/home/me/my job",
		"  /home/me/mnist-job  ":   "/home/me/mnist-job",
		"~/mnist-job":              filepath.Join(home, "mnist-job"),
		`"/home/me/quoted folder"`: "/home/me/quoted folder",
	}
	for in, want := range cases {
		if got := cleanFolderPath(in); got != want {
			t.Errorf("cleanFolderPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// a folder in a temp dir holding the given files, e.g. {"train.py": "print(1)"}
func jobFolder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestScanFolderPicksTheVersion(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"requirements only", map[string]string{"train.py": "x", "requirements.txt": "torch\n"}, "3.12"},
		{"pinned", map[string]string{"train.py": "x", "requirements.txt": "torch\n", ".python-version": "3.11.9\n"}, "3.11.9"},
		{"pinned without requirements", map[string]string{"train.py": "x", ".python-version": "3.13\n"}, "3.13"},
		{"plain script", map[string]string{"train.py": "x"}, ""},
	}
	for _, c := range cases {
		s := scanFolder(jobFolder(t, c.files))
		if s.err != nil || s.pythonVersion != c.want {
			t.Errorf("%s: version %q, err %v; want %q", c.name, s.pythonVersion, s.err, c.want)
		}
	}
}

func TestScanFolderRefusesAFile(t *testing.T) {
	dir := jobFolder(t, map[string]string{"train.py": "x"})
	s := scanFolder(filepath.Join(dir, "train.py"))
	if s.err == nil || s.err.Error() != "drop the folder, not train.py" {
		t.Errorf("err = %v, want \"drop the folder, not train.py\"", s.err)
	}
}

func press(k tea.KeyType) tea.KeyMsg { return tea.KeyMsg{Type: k} }

func typed(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// feeds keys and finishes any folder count they start, like bubbletea would run scanFolderCmd
// other commands, e.g. the cursor's blink timer, are dropped so the test doesn't wait on them
func feed(t *testing.T, m jobsModel, keys ...tea.KeyMsg) jobsModel {
	t.Helper()
	for _, k := range keys {
		m, _ = m.Update(k)
		if m.scanning != "" {
			m, _ = m.Update(folderScannedMsg(scanFolder(m.scanning)))
		}
	}
	return m
}

// what a fake send was asked to do
type sentJob struct {
	dir string
	run []string
	env *wire.Env
}

func TestJobsFormSendsAndShowsTheResult(t *testing.T) {
	dir := jobFolder(t, map[string]string{"train.py": "x", "requirements.txt": "torch\n"})
	got := make(chan sentJob, 1)
	m := newJobsModel("/data").WithSize(100, 40)
	m.funcs = JobsFuncs{Send: func(_ context.Context, dir string, run []string, env *wire.Env, progress func(JobProgress)) (JobOutcome, error) {
		got <- sentJob{dir, run, env}
		progress(JobProgress{JobID: "92029911-aaaa", Peer: "bravo"})
		progress(JobProgress{JobID: "92029911-aaaa", Peer: "bravo", Stage: "running python train.py", StageSeconds: 64})
		return JobOutcome{JobID: "92029911-aaaa", Peer: "bravo", ResultsDir: "/data/results/92029911-aaaa",
			Result: wire.ResultResponse{Status: wire.StatusDone, Output: []byte("epoch 1\ntest accuracy 0.98\n"),
				Files: []wire.ResultFile{{Name: "model.pt"}, {Name: "metrics.json"}}}}, nil
	}}

	m = feed(t, m, typed("n"), typed(dir), press(tea.KeyDown))
	if v := m.fields[fieldPython].Value(); v != "3.12" {
		t.Fatalf("python field = %q after counting the folder, want 3.12", v)
	}
	m = feed(t, m, press(tea.KeyDown), typed(`python train.py --epochs 10`), press(tea.KeyEnter))
	if m.mode != jobsConfirming {
		t.Fatalf("mode = %v, form error %q; want the confirm step", m.mode, m.formErr)
	}
	if v := m.View(); !strings.Contains(v, "send 2 files") || !strings.Contains(v, "python 3.12") {
		t.Errorf("confirm line missing from:\n%s", v)
	}

	m, cmd := m.Update(press(tea.KeyEnter))
	for cmd != nil {
		msg := cmd()
		if msg == nil {
			break
		}
		m, cmd = m.Update(msg)
	}

	sent := <-got
	if sent.dir != dir || strings.Join(sent.run, " ") != "python train.py --epochs 10" || sent.env == nil || sent.env.Version != "3.12" {
		t.Errorf("sent %+v", sent)
	}
	v := m.View()
	for _, want := range []string{"job 92029911 → bravo", "test accuracy 0.98", "saved 2 files to /data/results/92029911-aaaa"} {
		if !strings.Contains(v, want) {
			t.Errorf("view is missing %q:\n%s", want, v)
		}
	}
}

func TestJobsFormShowsAFailedSend(t *testing.T) {
	dir := jobFolder(t, map[string]string{"train.py": "x"})
	m := newJobsModel("/data").WithSize(100, 40)
	m.funcs = JobsFuncs{Send: func(context.Context, string, []string, *wire.Env, func(JobProgress)) (JobOutcome, error) {
		return JobOutcome{}, errors.New("no online peers to dispatch to")
	}}
	m = feed(t, m, typed("n"), typed(dir), press(tea.KeyDown), press(tea.KeyDown), typed("python train.py"), press(tea.KeyEnter))
	m, cmd := m.Update(press(tea.KeyEnter))
	m, _ = m.Update(cmd())

	if v := m.View(); !strings.Contains(v, "no online peers to dispatch to") {
		t.Errorf("view is missing the error:\n%s", v)
	}
}

func TestJobsFormRefusesWhatTheOtherNodeCantRun(t *testing.T) {
	dir := jobFolder(t, map[string]string{"train.py": "x"})
	m := newJobsModel("/data").WithSize(100, 40)
	m.funcs = JobsFuncs{Send: func(context.Context, string, []string, *wire.Env, func(JobProgress)) (JobOutcome, error) {
		t.Error("sent a job the form should have refused")
		return JobOutcome{}, nil
	}}
	m = feed(t, m, typed("n"), typed(dir), press(tea.KeyDown), typed("3"), press(tea.KeyDown), typed("python train.py"), press(tea.KeyEnter))
	if m.mode != jobsEditing || !strings.Contains(m.formErr, `"3" is not a version`) {
		t.Errorf("mode %v, error %q; want the bad version refused", m.mode, m.formErr)
	}

	m = feed(t, m, press(tea.KeyUp), press(tea.KeyBackspace), press(tea.KeyDown), typed(" | tee log"), press(tea.KeyEnter))
	if m.mode != jobsEditing || !strings.Contains(m.formErr, "no shell") {
		t.Errorf("mode %v, error %q; want the pipe refused", m.mode, m.formErr)
	}
}

func TestTypedVersionSurvivesANewFolder(t *testing.T) {
	first := jobFolder(t, map[string]string{"a.py": "x", "requirements.txt": "six\n"})
	second := jobFolder(t, map[string]string{"b.py": "x", "requirements.txt": "six\n"})
	m := newJobsModel("/data").WithSize(100, 40)
	m.funcs = JobsFuncs{Send: func(context.Context, string, []string, *wire.Env, func(JobProgress)) (JobOutcome, error) {
		return JobOutcome{}, nil
	}}
	m = feed(t, m, typed("n"), typed(first), press(tea.KeyDown), press(tea.KeyBackspace), typed("1"))
	m = feed(t, m, press(tea.KeyUp), press(tea.KeyCtrlU), typed(second), press(tea.KeyDown))
	if v := m.fields[fieldPython].Value(); v != "3.11" {
		t.Errorf("python field = %q, want the typed 3.11 kept", v)
	}
}

func TestJobsListShowsSentAndRan(t *testing.T) {
	now := time.Now()
	m := newJobsModel("/data").WithSize(120, 40)
	m.funcs = JobsFuncs{Recent: func(int) ([]db.JobRecord, error) {
		return []db.JobRecord{
			{JobID: "92029911-aaaa", Role: db.RoleSent, Kind: "mnist-job", PeerHostname: "bravo", Status: db.JobDone,
				StartedAt: now.Add(-88 * time.Second), FinishedAt: now, Files: []db.JobFile{{Name: "model.pt", Size: 229937}}},
			{JobID: "3f2e002e-bbbb", Role: db.RoleReceived, Kind: "mnist-job", PeerHostname: "alpha", Status: db.JobFailed,
				Error: "exit status 3", StartedAt: now.Add(-time.Hour), FinishedAt: now.Add(-time.Hour + 5*time.Second)},
		}, nil
	}}
	m = m.refresh()

	v := m.View()
	for _, want := range []string{"sent", "ran", "bravo", "alpha", "1m28s", "1 file"} {
		if !strings.Contains(v, want) {
			t.Errorf("list is missing %q:\n%s", want, v)
		}
	}

	m = feed(t, m, press(tea.KeyDown), press(tea.KeyEnter))
	v = m.View()
	for _, want := range []string{"ran for alpha", "exit status 3", "3f2e002e-bbbb"} {
		if !strings.Contains(v, want) {
			t.Errorf("details are missing %q:\n%s", want, v)
		}
	}
	m = feed(t, m, press(tea.KeyEsc), press(tea.KeyUp), press(tea.KeyEnter))
	if v := m.View(); !strings.Contains(v, "Files in /data/results/92029911-aaaa") || !strings.Contains(v, "model.pt") {
		t.Errorf("details of the sent job are missing its files:\n%s", v)
	}
}

func TestPickerUsesTheFolderItIsIn(t *testing.T) {
	dir := jobFolder(t, map[string]string{"train.py": "x", "requirements.txt": "six\n"})
	m := newJobsModel("/data").WithSize(100, 40)
	m.funcs = JobsFuncs{Send: func(context.Context, string, []string, *wire.Env, func(JobProgress)) (JobOutcome, error) {
		return JobOutcome{}, nil
	}}
	m = feed(t, m, typed("n"), press(tea.KeyCtrlO))
	if m.mode != jobsPicking {
		t.Fatalf("mode = %v after ctrl+o, want the picker", m.mode)
	}
	m.picker.CurrentDirectory = dir // as if the user had opened their way into it
	m = feed(t, m, typed("s"))
	if m.mode != jobsEditing || m.fields[fieldFolder].Value() != dir || m.fields[fieldPython].Value() != "3.12" {
		t.Errorf("mode %v, folder %q, python %q; want the picked folder counted", m.mode, m.fields[fieldFolder].Value(), m.fields[fieldPython].Value())
	}
}
