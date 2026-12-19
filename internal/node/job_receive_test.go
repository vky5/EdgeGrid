package node

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/edgegrid/edgegrid/internal/blob"
	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/task"
)

func TestCheckJobSpace(t *testing.T) {
	const mib = 1 << 20
	files := func(sizes ...int64) []task.JobFile {
		var out []task.JobFile
		for _, s := range sizes {
			out = append(out, task.JobFile{Size: s})
		}
		return out
	}
	cases := []struct {
		name  string
		free  uint64
		cap   string // max_blob_bytes, "" for the 10 GB default
		files []task.JobFile
		want  string // "" means accepted
	}{
		{"fits", 2 << 30, "", files(50*mib, 2*mib, 512), ""},
		{"no job files", 300 * mib, "", nil, ""},
		{"no room for the spare", 200 * mib, "", files(50 * mib), "not enough free space"},
		{"over the cap in total", 1 << 50, "", files(8<<30, 4<<30), "more than 10737418240 bytes in total"},
		{"over a smaller cap", 1 << 50, "1000", files(600, 600), "accepts at most 1000"},
		{"huge sizes don't wrap around", 1 << 50, "", files(1<<62, 1<<62, 1<<62, 1<<62), "in total"},
	}
	for _, c := range cases {
		n := nodeWithDir(t)
		withFreeSpace(t, c.free)
		if c.cap != "" {
			if err := os.WriteFile(filepath.Join(n.cfg.DataDir, maxBlobBytesFile), []byte(c.cap), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		err := n.checkJobSpace("laptop", c.files)
		if c.want == "" && err != nil {
			t.Errorf("%s: err = %v, want nil", c.name, err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
}

// the space check runs after the job ACL, so a stranger never learns how full this disk is
func TestJobSpaceIsCheckedOnlyForAllowedPeers(t *testing.T) {
	n, _ := nodeForTasks(t)
	withFreeSpace(t, 0)

	err := offerJob(t, n, "stranger", "train")
	if err == nil || !strings.Contains(err.Error(), "not accepting jobs from you") {
		t.Fatalf("stranger: err = %v, want the ACL refusal", err)
	}

	mustSet(t, jobACL.set(n.cfg.DataDir, "friend", "friend", true))
	err = offerJob(t, n, "friend", "train")
	if err == nil || !strings.Contains(err.Error(), "not enough free space") {
		t.Fatalf("friend: err = %v, want the space refusal", err)
	}
}

// a job folder on the sender, listed the way task send --dir lists it
func senderJob(t *testing.T, kind string, files map[string]string) (*task.Task, string) {
	t.Helper()
	dir := t.TempDir()
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list, err := task.ListJobFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := task.New(kind, task.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	tk.Run = []string{"python", "train.py"}
	tk.Files = list
	return tk, dir
}

// the sender's side after the yes: reads want and sends each file from dir
// stopAfter > 0 hangs up after that many files
func sendJobFiles(t *testing.T, conn net.Conn, tk *task.Task, dir string, stopAfter int) {
	t.Helper()
	want, err := task.ReadJobWant(conn, tk.Files)
	if err != nil {
		t.Errorf("read want: %v", err)
		return
	}
	for i, p := range want {
		if stopAfter > 0 && i == stopAfter {
			return
		}
		full := filepath.Join(dir, filepath.FromSlash(p))
		m, err := blob.BuildManifest(full, "application/octet-stream", 0)
		if err != nil {
			t.Error(err)
			return
		}
		if err := blob.Send(conn, full, m, nil); err != nil {
			return // the receiver refused or hung up; the test checks what it recorded
		}
	}
}

// offers a job through the real handlePeer path, then sends its files the way the sender will
func sendJob(t *testing.T, n *Node, stableID string, tk *task.Task, dir string, stopAfter int) error {
	t.Helper()
	sender, receiver := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.handlePeer(peerWho(stableID), taskHello(), receiver)
	}()
	err := task.Offer(sender, tk)
	if err == nil {
		sendJobFiles(t, sender, tk, dir, stopAfter)
	}
	sender.Close()
	<-done
	return err
}

func TestReceiveJobFilesSavesEachFileUnderItsPath(t *testing.T) {
	n := nodeWithDir(t)
	tk, src := senderJob(t, "train-mnist", map[string]string{
		"train.py":                         "print('hi')\n",
		"data/MNIST/raw/train-labels":      "labels",
		"data/MNIST/raw/train-labels.part": "not the temp file of the one above",
	})
	dest, err := jobDirFor(n.cfg.DataDir, tk.ID)
	if err != nil {
		t.Fatal(err)
	}

	sender, receiver := net.Pipe()
	defer sender.Close()
	errc := make(chan error, 1)
	go func() { errc <- n.receiveJobFiles(receiver, tk, dest) }()
	sendJobFiles(t, sender, tk, src, 0)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}

	for _, f := range tk.Files {
		got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(f.Path)))
		want, _ := os.ReadFile(filepath.Join(src, filepath.FromSlash(f.Path)))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s = %q, %v; want %q", f.Path, got, err, want)
		}
	}
	// nothing but the job's own files, no temp files left
	var found []string
	filepath.WalkDir(dest, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dest, p)
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if got := strings.Join(found, " "); got != "data/MNIST/raw/train-labels data/MNIST/raw/train-labels.part train.py" {
		t.Errorf("files in the job folder = %q", got)
	}
}

func jobRow(t *testing.T, n *Node, id string) db.TaskRecord {
	t.Helper()
	rec, err := n.history.Task(db.RoleReceived, id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// checks the slot is free and the job's folder is gone
func assertJobCleanedUp(t *testing.T, n *Node, id string) {
	t.Helper()
	if !n.taskSlot.TryClaim() {
		t.Error("the slot is still claimed")
	} else {
		n.taskSlot.Release()
	}
	dir, _ := jobDirFor(n.cfg.DataDir, id)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("job folder still there: %v", err)
	}
}

// a job runs its own command in its own folder, never a tasks.json entry with the same name
// the command reads a file it was sent and leaves a result file, like a training script
func TestAllowedJobRunsItsOwnCommandInItsFolder(t *testing.T) {
	n, marker := nodeForTasks(t)
	mustSet(t, jobACL.set(n.cfg.DataDir, "friend", "friend", true))
	tk, src := senderJob(t, "write", map[string]string{ // "write" is a tasks.json kind in nodeForTasks
		"train.sh":   `cat data/x.txt; printf trained > "$EDGEGRID_OUTPUT_DIR/model.pt"; pwd > "$EDGEGRID_OUTPUT_DIR/where.txt"`,
		"data/x.txt": "epoch 1 loss 0.21\n",
	})
	tk.Run = []string{"sh", "train.sh"}

	if err := sendJob(t, n, "friend", tk, src, 0); err != nil {
		t.Fatalf("an allowed job was refused: %v", err)
	}
	n.runs.Wait()

	rec := jobRow(t, n, tk.ID)
	if rec.Status != db.TaskDone || string(rec.Output) != "epoch 1 loss 0.21\n" || rec.Kind != "write" {
		t.Fatalf("row = %s %q output %q kind %q", rec.Status, rec.Error, rec.Output, rec.Kind)
	}
	var names []string
	for _, f := range rec.Files {
		names = append(names, f.Name)
	}
	if strings.Join(names, " ") != "model.pt where.txt" {
		t.Errorf("result files = %v", names)
	}
	// it ran inside runs/<task-id>/
	jobDir, _ := jobDirFor(n.cfg.DataDir, tk.ID)
	where, _ := os.ReadFile(filepath.Join(n.ResultsDir(tk.ID), "where.txt"))
	if strings.TrimSpace(string(where)) != jobDir {
		t.Errorf("ran in %q, want %q", strings.TrimSpace(string(where)), jobDir)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the tasks.json entry ran for a job")
	}
	assertJobCleanedUp(t, n, tk.ID)
}

func TestJobWhoseCommandFailsIsFailed(t *testing.T) {
	n, _ := nodeForTasks(t)
	mustSet(t, jobACL.set(n.cfg.DataDir, "friend", "friend", true))
	tk, src := senderJob(t, "train-mnist", map[string]string{"train.sh": "echo boom >&2; exit 3"})
	tk.Run = []string{"sh", "train.sh"}

	if err := sendJob(t, n, "friend", tk, src, 0); err != nil {
		t.Fatal(err)
	}
	n.runs.Wait()
	rec := jobRow(t, n, tk.ID)
	if rec.Status != db.TaskFailed || !strings.Contains(rec.Error, "exit status 3") || !strings.Contains(rec.Error, "boom") {
		t.Errorf("row = %s %q", rec.Status, rec.Error)
	}
	assertJobCleanedUp(t, n, tk.ID)
}

func TestJobWhoseFilesDontArriveIsFailed(t *testing.T) {
	cases := []struct {
		name   string
		tamper func(src string)
		stop   int
	}{
		{"a file changed after it was listed", func(src string) {
			os.WriteFile(filepath.Join(src, "train.py"), []byte("print('changed')\n"), 0o600)
		}, 0},
		{"the sender hangs up after one file", func(string) {}, 1},
	}
	for _, c := range cases {
		n, _ := nodeForTasks(t)
		mustSet(t, jobACL.set(n.cfg.DataDir, "friend", "friend", true))
		tk, src := senderJob(t, "train-mnist", map[string]string{"data/x.bin": "data", "train.py": "print('hi')\n"})
		c.tamper(src)

		if err := sendJob(t, n, "friend", tk, src, c.stop); err != nil {
			t.Fatalf("%s: offer refused: %v", c.name, err)
		}
		if rec := jobRow(t, n, tk.ID); rec.Status != db.TaskFailed || rec.Error != "job files didn't arrive" {
			t.Errorf("%s: row = %s %q", c.name, rec.Status, rec.Error)
		}
		assertJobCleanedUp(t, n, tk.ID)
	}
}

// A's sendJobFiles against B's receiveJobFiles, both real
func pipeJob(t *testing.T, tk *task.Task, src string) (sendErr, recvErr error, dest string) {
	t.Helper()
	a, b := nodeWithDir(t), nodeWithDir(t)
	dest, err := jobDirFor(b.cfg.DataDir, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	aConn, bConn := net.Pipe()
	errc := make(chan error, 1)
	go func() {
		err := b.receiveJobFiles(bConn, tk, dest)
		bConn.Close() // B hangs up on failure, as handlePeer does
		errc <- err
	}()
	sendErr = a.sendJobFiles(aConn, tk, src, "bravo")
	aConn.Close()
	return sendErr, <-errc, dest
}

func TestSendJobFilesReachesTheReceiver(t *testing.T) {
	tk, src := senderJob(t, "train-mnist", map[string]string{
		"train.py":                    "print('hi')\n",
		"data/MNIST/raw/train-labels": strings.Repeat("7", 5000),
	})
	sendErr, recvErr, dest := pipeJob(t, tk, src)
	if sendErr != nil || recvErr != nil {
		t.Fatalf("send %v, receive %v", sendErr, recvErr)
	}
	got, err := os.ReadFile(filepath.Join(dest, "data", "MNIST", "raw", "train-labels"))
	if err != nil || len(got) != 5000 {
		t.Errorf("train-labels = %d bytes, %v", len(got), err)
	}
}

func TestSendJobFilesSaysWhichFileChanged(t *testing.T) {
	tk, src := senderJob(t, "train-mnist", map[string]string{"train.py": "print('hi')\n"})
	os.WriteFile(filepath.Join(src, "train.py"), []byte("print('edited')\n"), 0o600)

	sendErr, recvErr, _ := pipeJob(t, tk, src)
	if sendErr == nil || sendErr.Error() != "train.py changed after it was listed; send again" {
		t.Errorf("send err = %v", sendErr)
	}
	if recvErr == nil {
		t.Error("the receiver finished without the file")
	}
}

func TestDispatchRefusesTheWrongKindOfTask(t *testing.T) {
	n := nodeWithDir(t)
	tk, src := senderJob(t, "train-mnist", map[string]string{"train.py": "x"})
	if _, err := n.DispatchTask(t.Context(), nil, tk); err == nil || !strings.Contains(err.Error(), "use DispatchJob") {
		t.Errorf("DispatchTask(job) err = %v", err)
	}
	hello, _ := task.New("hello", task.Requirements{})
	if _, err := n.DispatchJob(t.Context(), nil, hello, src); err == nil || !strings.Contains(err.Error(), "not a job") {
		t.Errorf("DispatchJob(hello) err = %v", err)
	}
}
