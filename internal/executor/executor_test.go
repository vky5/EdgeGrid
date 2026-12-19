package executor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func bare(kind string, entrypoint ...string) Definition {
	return Definition{Kind: kind, Runtime: RuntimeBare, Entrypoint: entrypoint}
}

func newTestExecutor(t *testing.T, defs ...Definition) (*Executor, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "runs")
	e, err := New(defs, []Runtime{Bare{}}, root)
	if err != nil {
		t.Fatal(err)
	}
	return e, root
}

func TestRunReturnsStdout(t *testing.T) {
	e, _ := newTestExecutor(t, bare("hello", "echo", "hello world"))

	out, err := e.Run(context.Background(), "hello", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "hello world\n" {
		t.Errorf("out = %q, want %q", out, "hello world\n")
	}
}

func TestRunFeedsInputOnStdin(t *testing.T) {
	e, _ := newTestExecutor(t, bare("echo", "cat"))

	out, err := e.Run(context.Background(), "echo", []byte(`{"x":1}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"x":1}` {
		t.Errorf("out = %q, want the input back", out)
	}
}

func TestRunReportsAFailingProcessWithItsStderr(t *testing.T) {
	e, _ := newTestExecutor(t, bare("fail", "sh", "-c", "echo boom >&2; exit 3"))

	_, err := e.Run(context.Background(), "fail", nil, "")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want a failure that includes stderr", err)
	}
}

func TestRunIsKilledWhenTheContextIsCancelled(t *testing.T) {
	e, _ := newTestExecutor(t, bare("sleep", "sleep", "30"))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := e.Run(ctx, "sleep", nil, "")
	if err == nil {
		t.Fatal("a cancelled run reported success")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("run took %v after cancellation, want it killed", took)
	}
}

func TestRunKeepsTheEndOfLongOutput(t *testing.T) {
	// 2 MB of zeros, then a last line: the zeros at the start are dropped, the last line survives
	e, _ := newTestExecutor(t, bare("chatty", "sh", "-c", "head -c 2000000 /dev/zero; echo test accuracy 0.9871"))

	out, err := e.Run(context.Background(), "chatty", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != maxOutput || !strings.HasSuffix(string(out), "test accuracy 0.9871\n") {
		t.Errorf("got %d bytes ending %q, want the last %d bytes", len(out), out[max(0, len(out)-30):], maxOutput)
	}
}

func TestFailedRunShowsTheEndOfItsErrors(t *testing.T) {
	// 10 KB of noise on stderr, then the line that says what broke
	e, _ := newTestExecutor(t, bare("crash", "sh", "-c", "head -c 10000 /dev/zero | tr '\\0' x >&2; echo 'ValueError: bad shape' >&2; exit 1"))

	_, err := e.Run(context.Background(), "crash", nil, "")
	if err == nil || !strings.Contains(err.Error(), "ValueError: bad shape") {
		t.Errorf("err = %.200v…, want the last line of stderr in it", err)
	}
}

func TestTailBuffer(t *testing.T) {
	b := &tailBuffer{limit: 10}
	b.Write([]byte("hello "))
	b.Write([]byte("world, bye\n"))
	if got := b.String(); got != "orld, bye\n" {
		t.Errorf("got %q", got)
	}
	small := &tailBuffer{limit: 10}
	small.Write([]byte("hi\n"))
	if got := small.String(); got != "hi\n" {
		t.Errorf("got %q", got)
	}
	// many small writes past twice the limit still end with the last 10 bytes
	many := &tailBuffer{limit: 10}
	for i := 0; i < 100; i++ {
		many.Write([]byte{byte('a' + i%26)})
	}
	if got := many.String(); got != "mnopqrstuv" {
		t.Errorf("got %q", got)
	}
}

func TestRunCleansUpItsWorkDir(t *testing.T) {
	e, root := newTestExecutor(t, bare("touch", "touch", "leftover"))

	if _, err := e.Run(context.Background(), "touch", nil, ""); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%d run dir(s) left behind", len(entries))
	}
}

func TestSupports(t *testing.T) {
	e, _ := newTestExecutor(t,
		bare("hello", "echo"),
		Definition{Kind: "needs-model", Runtime: RuntimeBare, Entrypoint: []string{"true"}, Artifacts: []Artifact{{URL: "x"}}},
		Definition{Kind: "in-container", Runtime: "container", Entrypoint: []string{"true"}},
	)

	cases := map[string]bool{
		"hello":        true,
		"needs-model":  false, // artifact fetching isn't built
		"in-container": false, // runtime not installed
		"missing":      false,
	}
	for kind, want := range cases {
		if got := e.Supports(kind); got != want {
			t.Errorf("Supports(%q) = %v, want %v", kind, got, want)
		}
	}
	if _, err := e.Run(context.Background(), "needs-model", nil, ""); err == nil {
		t.Error("Run accepted a kind Supports rejects")
	}
}

func TestNewRejectsBadDefinitions(t *testing.T) {
	cases := map[string][]Definition{
		"empty kind":     {bare("", "true")},
		"no runtime":     {{Kind: "x", Entrypoint: []string{"true"}}},
		"no entrypoint":  {{Kind: "x", Runtime: RuntimeBare}},
		"duplicate kind": {bare("x", "true"), bare("x", "true")},
	}
	for name, defs := range cases {
		if _, err := New(defs, []Runtime{Bare{}}, t.TempDir()); err == nil {
			t.Errorf("New accepted a registry with %s", name)
		}
	}
}

func TestLoadDefinitions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	body := `[{"kind":"hello","runtime":"bare","entrypoint":["echo","hello world"]}]`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	defs, err := LoadDefinitions(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 1 || defs[0].Kind != "hello" || defs[0].Runtime != RuntimeBare || len(defs[0].Entrypoint) != 2 {
		t.Errorf("defs = %+v", defs)
	}

	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDefinitions(path); err == nil {
		t.Error("garbled registry was accepted")
	}
}

func TestRunTellsTheProgramWhereToSaveFiles(t *testing.T) {
	e, root := newTestExecutor(t, bare("train", "sh", "-c", `echo trained > "$EDGEGRID_OUTPUT_DIR/model.pt"; echo done`))
	outDir := filepath.Join(t.TempDir(), "results", "a7d40e19")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}

	out, err := e.Run(context.Background(), "train", nil, outDir)
	if err != nil || string(out) != "done\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
	b, err := os.ReadFile(filepath.Join(outDir, "model.pt"))
	if err != nil || string(b) != "trained\n" {
		t.Errorf("model.pt = %q, %v; want it kept in outDir", b, err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("%d run dir(s) left behind", len(entries))
	}
}

func TestRunWithoutOutDirSetsNoVariable(t *testing.T) {
	t.Setenv(OutputDirEnv, "") // the node's own environment shouldn't leak a value into the test
	e, _ := newTestExecutor(t, bare("show", "sh", "-c", `echo "[$EDGEGRID_OUTPUT_DIR]"`))
	out, err := e.Run(context.Background(), "show", nil, "")
	if err != nil || string(out) != "[]\n" {
		t.Errorf("out %q, err %v", out, err)
	}
}

func TestRunJobRunsInItsFolderWithTheOutputDir(t *testing.T) {
	e, err := New(nil, []Runtime{Bare{}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, outDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "job.sh"), []byte(`pwd; echo "$EDGEGRID_OUTPUT_DIR"; cat`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := e.RunJob(t.Context(), dir, []string{"sh", "job.sh"}, []byte("in"), outDir)
	if err != nil {
		t.Fatal(err)
	}
	if want := dir + "\n" + outDir + "\nin"; string(out) != want {
		t.Errorf("out = %q, want %q", out, want)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the job folder is the caller's to delete: %v", err)
	}
}

func TestRunJobWithoutAPlainRuntime(t *testing.T) {
	e, _ := New(nil, nil, t.TempDir())
	if _, err := e.RunJob(t.Context(), t.TempDir(), []string{"true"}, nil, ""); err == nil {
		t.Error("ran a job with no runtime")
	}
}
