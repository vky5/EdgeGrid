package task

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckJobPath(t *testing.T) {
	cases := []struct {
		path string
		ok   bool
	}{
		{"train.py", true},
		{"requirements.txt", true},
		{"data/MNIST/raw/train-images-idx3-ubyte", true},
		{"data/images/cat 01.png", true},
		{"données/é.csv", true},

		{"", false},
		{"..", false},
		{".", false},
		{"../x", false},
		{"data/../../x", false},
		{"/etc/passwd", false},
		{"data/", false},
		{"data//x", false},
		{".git/config", false},
		{"data/.env", false},
		{"x.", false},
		{`data\x`, false},
		{`..\x`, false},
		{"C:/x", false},
		{"data/nul.txt", false},
		{"CON", false},
		{"a\x00b", false},
		{"data/a\nb", false},
		{" x", false},
		{"data/" + strings.Repeat("a", 300), false},
	}
	for _, c := range cases {
		err := CheckJobPath(c.path)
		if c.ok && err != nil {
			t.Errorf("CheckJobPath(%q) = %v, want nil", c.path, err)
		}
		if !c.ok && err == nil {
			t.Errorf("CheckJobPath(%q) = nil, want an error", c.path)
		}
	}
}

// writes files into a fresh folder; a name ending in "/" makes an empty folder
func jobDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestListJobFilesSkipsHidden(t *testing.T) {
	dir := jobDir(t, map[string]string{
		"train.py":                    "print('hi')\n",
		"requirements.txt":            "torch==2.15.0\n",
		"data/MNIST/raw/train-labels": "labels",
		".git/config":                 "x",
		".venv/bin/python":            "x",
		".env":                        "SECRET=1",
		"data/.DS_Store":              "x",
		"empty/":                      "",
	})
	files, err := ListJobFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	want := "data/MNIST/raw/train-labels requirements.txt train.py"
	if got := strings.Join(paths, " "); got != want {
		t.Errorf("paths = %q, want %q", got, want)
	}
	// from: printf "print('hi')\n" | sha256sum
	wantTrain := JobFile{Path: "train.py", Size: 12, SHA256: "caf026f25d7140209f98072605307a438914b9ce6f3c14b23d15d9667241de52"}
	if files[2] != wantTrain {
		t.Errorf("train.py = %+v, want %+v", files[2], wantTrain)
	}
}

func TestListJobFilesRefusesADeviceName(t *testing.T) {
	_, err := ListJobFiles(jobDir(t, map[string]string{"train.py": "x", "nul.txt": "x"}))
	if err == nil || !strings.Contains(err.Error(), "unsafe file path") {
		t.Errorf("err = %v, want an unsafe path refusal", err)
	}
}

func TestListJobFilesRefusesALink(t *testing.T) {
	dir := jobDir(t, map[string]string{"train.py": "x"})
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "data")); err != nil {
		t.Skip("can't make links here:", err)
	}
	_, err := ListJobFiles(dir)
	if err == nil || !strings.Contains(err.Error(), "data is a link") {
		t.Errorf("err = %v, want a link refusal", err)
	}
}
