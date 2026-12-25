package job

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/edgegrid/edgegrid/internal/job/wire"
)

func TestNewFolderJob(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"train.py": "print(1)", "requirements.txt": "six\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tk, err := NewFolderJob(dir, "mnist-job", []string{"python", "train.py"}, &wire.Env{Kind: "python", Version: "3.12"})
	if err != nil || tk.Kind != "mnist-job" || len(tk.Files) != 2 || tk.Env == nil || tk.ID == "" {
		t.Fatalf("job = %+v, %v; want mnist-job with 2 files and python 3.12", tk, err)
	}

	if _, err := NewFolderJob(dir, "mnist-job", []string{"python", "train.py"}, &wire.Env{Kind: "python", Version: "3"}); err == nil || !strings.Contains(err.Error(), "is not a version") {
		t.Errorf("bad version: err = %v", err)
	}
	if _, err := NewFolderJob(filepath.Join(dir, "missing"), "x", []string{"true"}, nil); err == nil || !strings.HasPrefix(err.Error(), "reading ") {
		t.Errorf("missing folder: err = %v", err)
	}
}
