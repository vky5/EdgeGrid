package profile

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// a second EdgeGrid on the same profile is refused, and told who holds it
func TestSecondLockOnTheSameProfileIsRefused(t *testing.T) {
	dir := t.TempDir()
	first, err := TakeLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()

	_, err = TakeLock(dir)
	if !errors.Is(err, ErrInUse) {
		t.Fatalf("second lock: %v, want ErrInUse", err)
	}
	if want := "pid " + strconv.Itoa(os.Getpid()); !strings.Contains(err.Error(), want) {
		t.Errorf("message %q doesn't name the holder (%s)", err, want)
	}
}

// e.g. test-cluster and 2nd-cluster running side by side on one machine
func TestDifferentProfilesLockIndependently(t *testing.T) {
	a, err := TakeLock(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	b, err := TakeLock(t.TempDir())
	if err != nil {
		t.Fatalf("second profile refused: %v", err)
	}
	b.Release()
}

// after the first EdgeGrid closes, the profile can be used again; release twice is fine
func TestReleasedLockCanBeTakenAgain(t *testing.T) {
	dir := t.TempDir()
	l, err := TakeLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	l.Release()
	again, err := TakeLock(dir)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again.Release()
}

// a holder killed outright (kill -9, so no Close) still frees the profile
func TestKilledHolderFreesTheLock(t *testing.T) {
	dir := t.TempDir()
	holder := exec.Command(os.Args[0], "-test.run=^TestLockHolderProcess$")
	holder.Env = append(os.Environ(), "EDGEGRID_LOCK_HOLDER_DIR="+dir)
	out, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	if line, _ := bufio.NewReader(out).ReadString('\n'); strings.TrimSpace(line) != "locked" {
		holder.Process.Kill()
		t.Fatalf("holder said %q, want locked", line)
	}

	if _, err := TakeLock(dir); !errors.Is(err, ErrInUse) {
		t.Fatalf("while held by another process: %v, want ErrInUse", err)
	}
	holder.Process.Kill()
	holder.Wait()

	l, err := TakeLock(dir)
	if err != nil {
		t.Fatalf("after the holder was killed: %v", err)
	}
	l.Release()
}

// not a real test: the other process for TestKilledHolderFreesTheLock, which takes the lock and waits
func TestLockHolderProcess(t *testing.T) {
	dir := os.Getenv("EDGEGRID_LOCK_HOLDER_DIR")
	if dir == "" {
		t.Skip("only runs as the helper process")
	}
	if _, err := TakeLock(dir); err != nil {
		os.Stdout.WriteString("error: " + err.Error() + "\n")
		os.Exit(1)
	}
	os.Stdout.WriteString("locked\n")
	select {}
}
