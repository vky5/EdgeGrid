package job

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/discovery"
	"github.com/edgegrid/edgegrid/internal/disk"
	"github.com/edgegrid/edgegrid/internal/node"
)

// a runner on a node with its own data folder and no tailnet; Close runs at the end of the test
// free space reads as plenty, so tests don't depend on how full the machine running them is
// env builds fail unless the test gives a fake uv, so no test downloads into ~/.edgegrid
func nodeWithDir(t *testing.T) *Runner {
	t.Helper()
	withFreeSpace(t, 1<<60)
	withEnvRoot(t, func() (string, error) { return "", errors.New("test: no env folder, use withFakeUV") })
	r := New(node.Local(t.TempDir(), nil), 5)
	t.Cleanup(r.Close)
	return r
}

// the same with a database open, as a real node has
func nodeWithStore(t *testing.T) *Runner {
	t.Helper()
	r := nodeWithDir(t)
	s, err := db.Open(filepath.Join(r.node.DataDir(), "edgegrid.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() }) // registered after Close, so it runs before: Close first stops the job writing to it
	r.node = node.Local(r.node.DataDir(), s)
	return r
}

// fakes the free-space lookup, and puts the real one back after the test
func withFreeSpace(t *testing.T, free uint64) {
	t.Helper()
	old := disk.FreeBytes
	disk.FreeBytes = func(string) (uint64, error) { return free, nil }
	t.Cleanup(func() { disk.FreeBytes = old })
}

// hands conn to the handler New registered for intent, as node does when stableID connects, then hangs up
func serve(r *Runner, stableID string, intent discovery.IntentType, conn net.Conn) {
	from := node.From{StableID: stableID, Name: "peer"}
	switch intent {
	case discovery.IntentJob:
		_ = r.receiveJob(from, conn)
	case discovery.IntentResult:
		r.receiveResult(from, conn)
	}
	conn.Close()
}

// points env builds at a folder, and puts the real one back after the test
func withEnvRoot(t *testing.T, root func() (string, error)) {
	t.Helper()
	old := envRoot
	envRoot = root
	t.Cleanup(func() { envRoot = old })
}

// a uv that logs each call's arguments to <root>/calls, passes the env build, and runs whatever follows "--"
const fakeUV = `#!/bin/sh
printf '%s\n' "$*" >> "$(dirname "$0")/../../calls"
while [ "$1" != "--" ]; do shift; done
shift
[ "$*" = "python -c pass" ] && exit 0
exec "$@"
`

// a uv whose env build fails the way a missing package does
const failingUV = `#!/bin/sh
echo "× No solution found when resolving dependencies: torchh was not found" >&2
exit 1
`

// sets up an env folder holding script as uv, so env builds use it instead of downloading; returns the folder
func withFakeUV(t *testing.T, script string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "tools", "uv-0.14.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "uv"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	withEnvRoot(t, func() (string, error) { return root, nil })
	return root
}
