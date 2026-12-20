package wire

import (
	"bytes"
	"errors"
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
		err := CheckPath(c.path)
		if c.ok && err != nil {
			t.Errorf("CheckPath(%q) = %v, want nil", c.path, err)
		}
		if !c.ok && err == nil {
			t.Errorf("CheckPath(%q) = nil, want an error", c.path)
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
	files, err := ListFiles(dir)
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
	wantTrain := File{Path: "train.py", Size: 12, SHA256: "caf026f25d7140209f98072605307a438914b9ce6f3c14b23d15d9667241de52"}
	if files[2] != wantTrain {
		t.Errorf("train.py = %+v, want %+v", files[2], wantTrain)
	}
}

func TestListJobFilesRefusesADeviceName(t *testing.T) {
	_, err := ListFiles(jobDir(t, map[string]string{"train.py": "x", "nul.txt": "x"}))
	if err == nil || !strings.Contains(err.Error(), "unsafe file path") {
		t.Errorf("err = %v, want an unsafe path refusal", err)
	}
}

func TestListJobFilesRefusesALink(t *testing.T) {
	dir := jobDir(t, map[string]string{"train.py": "x"})
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "data")); err != nil {
		t.Skip("can't make links here:", err)
	}
	_, err := ListFiles(dir)
	if err == nil || !strings.Contains(err.Error(), "data is a link") {
		t.Errorf("err = %v, want a link refusal", err)
	}
}

// a real-looking sha256 for list checks; the contents don't matter here
const fakeSHA = "caf026f25d7140209f98072605307a438914b9ce6f3c14b23d15d9667241de52"

func sampleJob(t *testing.T, files ...File) *Job {
	t.Helper()
	tk, err := New("train-mnist", []string{"python", "train.py"})
	if err != nil {
		t.Fatal(err)
	}
	tk.Files = files
	return tk
}

func TestValidateJob(t *testing.T) {
	ok := File{Path: "train.py", Size: 12, SHA256: fakeSHA}
	cases := []struct {
		name string
		edit func(*Job)
		want string // "" means valid
	}{
		{"job", func(*Job) {}, ""},
		{"job without files", func(tk *Job) { tk.Files = nil }, ""},
		{"run empty string", func(tk *Job) { tk.Run = []string{""} }, "run is empty"},
		{"run empty list", func(tk *Job) { tk.Run = []string{} }, "run is empty"},
		{"no run", func(tk *Job) { tk.Run = nil }, "run is empty"},
		{"no kind", func(tk *Job) { tk.Kind = "" }, "kind is empty"},
		{"unsafe path", func(tk *Job) { tk.Files = []File{{Path: "../x", SHA256: fakeSHA}} }, "unsafe file path"},
		{"twice", func(tk *Job) { tk.Files = []File{ok, ok} }, "listed twice"},
		{"case only", func(tk *Job) {
			tk.Files = []File{{Path: "Data/x", SHA256: fakeSHA}, {Path: "data/x", SHA256: fakeSHA}}
		}, "differ only in case"},
		{"negative size", func(tk *Job) { tk.Files = []File{{Path: "x", Size: -1, SHA256: fakeSHA}} }, "negative size"},
		{"short hash", func(tk *Job) { tk.Files = []File{{Path: "x", SHA256: "abc"}} }, "bad sha256"},
		{"not hex", func(tk *Job) { tk.Files = []File{{Path: "x", SHA256: strings.Repeat("z", 64)}} }, "bad sha256"},
	}
	for _, c := range cases {
		tk := sampleJob(t, ok)
		c.edit(tk)
		err := tk.Validate()
		if c.want == "" && err != nil {
			t.Errorf("%s: err = %v, want nil", c.name, err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
}

func TestJobRoundTripsAndOldVersionIsRefused(t *testing.T) {
	var buf bytes.Buffer
	job := sampleJob(t, File{Path: "data/MNIST/raw/x", Size: 5, SHA256: fakeSHA})
	job.Env = &Env{Kind: "python", Version: "3.12"}
	if err := WriteJob(&buf, job); err != nil {
		t.Fatal(err)
	}
	if v := buf.Bytes()[0]; v != wireVersion {
		t.Errorf("version = %d, want %d", v, wireVersion)
	}
	got, err := ReadJob(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != "train-mnist" || strings.Join(got.Run, " ") != "python train.py" || len(got.Files) != 1 || got.Files[0] != job.Files[0] || got.Env == nil || *got.Env != *job.Env {
		t.Errorf("round trip = %+v", got)
	}

	// an old "job send hello" from before jobs went as version 1
	buf.Reset()
	buf.Write([]byte{1, 0, 0, 0, 2})
	buf.WriteString("{}")
	if _, err := ReadJob(&buf); !errors.Is(err, ErrUnsupportedVersion) {
		t.Errorf("version 1: err = %v, want ErrUnsupportedVersion", err)
	}
}

func TestJobWant(t *testing.T) {
	files := []File{{Path: "train.py"}, {Path: "data/x.bin"}}
	cases := []struct {
		name string
		want []string
		err  string
	}{
		{"all, any order", []string{"data/x.bin", "train.py"}, ""},
		{"none", []string{}, ""},
		{"not offered", []string{"secret.txt"}, "not in the offer"},
		{"twice", []string{"train.py", "train.py"}, "wanted twice"},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		if err := WriteWant(&buf, c.want); err != nil {
			t.Fatal(err)
		}
		got, err := ReadWant(&buf, files)
		if c.err == "" {
			if err != nil || strings.Join(got, " ") != strings.Join(c.want, " ") {
				t.Errorf("%s: got %v, %v", c.name, got, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.err)
		}
	}
}
