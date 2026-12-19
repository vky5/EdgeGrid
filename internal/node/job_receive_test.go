package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
