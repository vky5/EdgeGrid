package python

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCheckVersion(t *testing.T) {
	for _, v := range []string{"3.12", "3.9", "3.12.8", "3.13.10"} {
		if err := CheckVersion(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	// a command, a path, a flag, Python 2, no minor, nothing
	for _, v := range []string{"3.12; rm -rf ~", "../x", "--index-url=x", "2.7", "3", ""} {
		if err := CheckVersion(v); err == nil {
			t.Errorf("%q was accepted", v)
		}
	}
}

// a root folder holding script as EdgeGrid's uv, so Prepare runs it instead of downloading
// the fake uv writes its arguments to <root>/calls and its UV_ settings to <root>/settings
func rootWithUV(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake uv is a shell script")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "tools", "uv-"+uvVersion)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "uv"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

const loggingUV = `#!/bin/sh
printf '%s\n' "$*" >> "$(dirname "$0")/../../calls"
env | grep '^UV_' | sort >> "$(dirname "$0")/../../settings"
`

func TestPrepareBuildsWithRequirementsAndReturnsTheCommand(t *testing.T) {
	root := rootWithUV(t, loggingUV)
	job := t.TempDir()
	os.WriteFile(filepath.Join(job, "requirements.txt"), []byte("numpy\n"), 0o644)

	command, env, err := Prepare(context.Background(), root, job, "3.12", []string{"python", "train.py", "--epochs", "3"})
	if err != nil {
		t.Fatal(err)
	}
	uv := filepath.Join(root, "tools", "uv-0.14.0", "uv")
	want := uv + " run --no-project --python 3.12 --with-requirements requirements.txt -- python train.py --epochs 3"
	if got := strings.Join(command, " "); got != want {
		t.Errorf("command = %s\nwant      %s", got, want)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "calls"))
	if got := string(calls); got != "run --no-project --python 3.12 --with-requirements requirements.txt -- python -c pass\n" {
		t.Errorf("build call = %q", got)
	}
	settings, _ := os.ReadFile(filepath.Join(root, "settings"))
	for _, s := range []string{
		"UV_CACHE_DIR=" + filepath.Join(root, "uv-cache"),
		"UV_PYTHON_INSTALL_DIR=" + filepath.Join(root, "pythons"),
		"UV_PYTHON_PREFERENCE=only-managed",
		"UV_NO_CONFIG=1",
	} {
		if !strings.Contains(string(settings), s+"\n") {
			t.Errorf("the build ran without %s; it had:\n%s", s, settings)
		}
		if !strings.Contains(strings.Join(env, "\n")+"\n", s+"\n") {
			t.Errorf("the job's settings miss %s", s)
		}
	}
}

// index lines go on uv's command line for both calls, since uv ignores them inside the file
func TestPreparePassesIndexLines(t *testing.T) {
	root := rootWithUV(t, loggingUV)
	job := t.TempDir()
	os.WriteFile(filepath.Join(job, "requirements.txt"), []byte("--extra-index-url https://download.pytorch.org/whl/cpu\ntorch\n"), 0o644)

	command, _, err := Prepare(context.Background(), root, job, "3.12", []string{"python", "train.py"})
	if err != nil {
		t.Fatal(err)
	}
	args := "run --no-project --python 3.12 --extra-index-url https://download.pytorch.org/whl/cpu --with-requirements requirements.txt --"
	calls, _ := os.ReadFile(filepath.Join(root, "calls"))
	if got := string(calls); got != args+" python -c pass\n" {
		t.Errorf("build call = %q", got)
	}
	if got := strings.Join(command[1:], " "); got != args+" python train.py" {
		t.Errorf("run = %q", got)
	}
}

// an http:// index fails the env before uv runs at all
func TestPrepareRefusesAnHTTPIndex(t *testing.T) {
	root := rootWithUV(t, loggingUV)
	job := t.TempDir()
	os.WriteFile(filepath.Join(job, "requirements.txt"), []byte("--index-url http://pypi.example.com/simple\nsix\n"), 0o644)

	_, _, err := Prepare(context.Background(), root, job, "3.12", []string{"python", "x.py"})
	if err == nil || !strings.Contains(err.Error(), "must be an https:// address") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "calls")); err == nil {
		t.Error("uv ran with an http:// index")
	}
}

func TestPrepareWithoutRequirements(t *testing.T) {
	root := rootWithUV(t, loggingUV)
	if _, _, err := Prepare(context.Background(), root, t.TempDir(), "3.11", []string{"python", "x.py"}); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(root, "calls"))
	if got := string(calls); got != "run --no-project --python 3.11 -- python -c pass\n" {
		t.Errorf("build call = %q, want no --with-requirements", got)
	}
}

func TestPrepareFailureCarriesUVsReason(t *testing.T) {
	root := rootWithUV(t, "#!/bin/sh\necho '× No solution found when resolving dependencies: torchh was not found' >&2\nexit 1\n")
	_, _, err := Prepare(context.Background(), root, t.TempDir(), "3.12", []string{"python", "x.py"})
	if err == nil || err.Error() != "python env: × No solution found when resolving dependencies: torchh was not found" {
		t.Fatalf("err = %v", err)
	}
}

func TestPrepareTimesOut(t *testing.T) {
	root := rootWithUV(t, "#!/bin/sh\necho resolving\nexec sleep 30\n")
	old := PrepareTimeout
	PrepareTimeout = 200 * time.Millisecond
	t.Cleanup(func() { PrepareTimeout = old })

	start := time.Now()
	_, _, err := Prepare(context.Background(), root, t.TempDir(), "3.12", []string{"python", "x.py"})
	if err == nil || !strings.HasPrefix(err.Error(), "python env: took longer than 200ms: resolving") {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v to give up", d)
	}
}

func TestPrepareRefusesABadVersion(t *testing.T) {
	if _, _, err := Prepare(context.Background(), t.TempDir(), t.TempDir(), "3; rm -rf ~", nil); err == nil {
		t.Fatal("a bad version reached uv")
	}
}

// builds a real Python 3.12 env with real uv and runs inside it; run with EDGEGRID_NET_TESTS=1
func TestPrepareRealEnv(t *testing.T) {
	if os.Getenv("EDGEGRID_NET_TESTS") != "1" {
		t.Skip("set EDGEGRID_NET_TESTS=1 to download uv and Python")
	}
	root, job := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(job, "requirements.txt"), []byte("six==1.17.0\n"), 0o644)

	command, env, err := Prepare(context.Background(), root, job, "3.12", []string{"python", "-c", "import sys, six; print(sys.version_info[:2], sys.prefix)"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = job
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if !strings.Contains(string(out), "(3, 12)") || !strings.Contains(string(out), filepath.Join(root, "uv-cache")) {
		t.Errorf("ran in %q, want Python 3.12 from the env under %s", out, root)
	}
}
