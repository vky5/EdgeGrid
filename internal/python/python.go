// Package python sets up the Python environment a job asks for, using EdgeGrid's own uv and the job's requirements.txt.
package python

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// what a Python version may look like: 3.12 or 3.12.8, so nothing else reaches uv's command line
var versionPattern = regexp.MustCompile(`^3\.[0-9]{1,2}(\.[0-9]{1,3})?$`)

// refuses a version that isn't 3.X or 3.X.Y
//
//	"3.12", "3.12.8"                    → nil
//	"3.12; rm -rf ~", "2.7", "3", ""    → `python env: "3" is not a version like 3.12 or 3.12.8`
func CheckVersion(version string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("python env: %q is not a version like 3.12 or 3.12.8", version)
	}
	return nil
}

// the most a Python env may take to build, downloading uv, Python and packages included
// kept apart from the job's own time, so a slow torch install fails as "python env", not as the job
var PrepareTimeout = 30 * time.Minute

// how much of uv's error output goes into the job's error, the last 2 KiB, where uv says what went wrong
const maxPrepareError = 2 << 10

// the settings uv runs with, all under root (~/.edgegrid), shared by every profile on this machine
//
//	UV_CACHE_DIR=~/.edgegrid/uv-cache            downloaded packages and the built envs
//	UV_PYTHON_INSTALL_DIR=~/.edgegrid/pythons    one folder per Python version uv downloaded
//	UV_PYTHON_PREFERENCE=only-managed            never this machine's own Python, so every node runs the same one
//	UV_NO_CONFIG=1                               ignore any uv.toml the machine's owner has
func uvEnv(root string) []string {
	return []string{
		"UV_CACHE_DIR=" + filepath.Join(root, "uv-cache"),
		"UV_PYTHON_INSTALL_DIR=" + filepath.Join(root, "pythons"),
		"UV_PYTHON_PREFERENCE=only-managed",
		"UV_NO_CONFIG=1",
	}
}

// the uv run arguments for a version, with the job's requirements.txt and the package servers it names, if its folder has one
//
//	"3.12", requirements.txt is torch            → run --no-project --python 3.12 --with-requirements requirements.txt
//	"3.12", it also has --extra-index-url https://download.pytorch.org/whl/cpu
//	    → run --no-project --python 3.12 --extra-index-url https://download.pytorch.org/whl/cpu --with-requirements requirements.txt
//	"3.12", no requirements.txt                  → run --no-project --python 3.12
//	"3.12", it names an http:// index            → `python env: requirements.txt line 1: index http://… must be an https:// address`
func uvRunArgs(version, jobDir string) ([]string, error) {
	args := []string{"run", "--no-project", "--python", version}
	path := filepath.Join(jobDir, "requirements.txt")
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return args, nil
	}
	indexes, err := indexArgs(path)
	if err != nil {
		return nil, err
	}
	args = append(args, indexes...)
	return append(args, "--with-requirements", "requirements.txt"), nil
}

// builds the env for a job in jobDir and returns the command that runs run inside it, plus the settings to run it with
// the build is a run of `python -c pass` in the env, so the job's own command starts with everything installed
//
//	Prepare(ctx, "~/.edgegrid", ".../runs/a7d40e19-…", "3.12", [python train.py])
//	    → [~/.edgegrid/tools/uv-0.14.0/uv run --no-project --python 3.12 --with-requirements requirements.txt -- python train.py],
//	      [UV_CACHE_DIR=… UV_PYTHON_INSTALL_DIR=… UV_PYTHON_PREFERENCE=only-managed UV_NO_CONFIG=1], nil
//	requirements.txt names a package that doesn't exist
//	    → `python env: × No solution found when resolving dependencies: …`
//	the build takes longer than PrepareTimeout
//	    → `python env: took longer than 30m0s: …`
func Prepare(ctx context.Context, root, jobDir, version string, run []string) (command, env []string, err error) {
	if err := CheckVersion(version); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, PrepareTimeout)
	defer cancel()

	uv, err := UV(ctx, filepath.Join(root, "tools"))
	if err != nil {
		return nil, nil, err
	}
	// the same args for the build and the run, so the run finds the env the build made
	args, err := uvRunArgs(version, jobDir)
	if err != nil {
		return nil, nil, err
	}
	env = uvEnv(root)

	build := exec.CommandContext(ctx, uv, append(args, "--", "python", "-c", "pass")...)
	build.Dir = jobDir
	build.Env = append(os.Environ(), env...)
	build.WaitDelay = 5 * time.Second
	if out, err := build.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > maxPrepareError {
			msg = "…" + msg[len(msg)-maxPrepareError:]
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, nil, fmt.Errorf("python env: took longer than %v: %s", PrepareTimeout, msg)
		}
		if msg == "" {
			msg = err.Error()
		}
		return nil, nil, fmt.Errorf("python env: %s", msg)
	}

	command = append(append([]string{uv}, args...), "--")
	return append(command, run...), env, nil
}
