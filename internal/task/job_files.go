package task

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/edgegrid/edgegrid/internal/blob"
)

// one file of a job, as listed in the offer
//
//	{"path":"data/MNIST/raw/train-images-idx3-ubyte","size":47040016,"sha256":"3f…"}
type JobFile struct {
	Path   string `json:"path"` // always "/", relative to the job folder
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// checks a file path sent with a job, before the receiver makes any folder or file for it
// paths always use "/", whatever OS the sender runs, and every part must be a plain, safe name
//
//	"train.py"                                → nil
//	"data/MNIST/raw/train-images-idx3-ubyte"  → nil
//	"../tsnet/tailscaled.state"               → error, would leave the job's folder
//	"/etc/passwd"                             → error, starts from the root
//	"data//x" or "data/"                      → error, empty part
//	".git/config" or "data/.env"              → error, hidden names are never sent
//	`data\x` or "C:/x"                        → error, Windows path characters
//	"data/nul.txt"                            → error, a device name on Windows
func CheckJobPath(path string) error {
	if path == "" {
		return fmt.Errorf("task: empty file path")
	}
	for part := range strings.SplitSeq(path, "/") {
		// SafeName changes anything risky, so a part that comes back different is refused
		if part == "" || blob.SafeName(part) != part {
			return fmt.Errorf("task: unsafe file path %q", path)
			}
	}
	return nil
}

// checks a job's file list before the receiver says yes: safe paths, each listed once, sane sizes and hashes
// two paths that differ only in case are refused, since Windows and macOS would save them as one file
//
//	[train.py data/x.bin]                  → nil
//	[train.py train.py]                    → "task: file \"train.py\" listed twice"
//	[Data/x.bin data/x.bin]                → "task: files \"Data/x.bin\" and \"data/x.bin\" differ only in case"
//	[../x]                                 → "task: unsafe file path \"../x\""
//	size -1                                → "task: file \"train.py\" has negative size -1"
//	sha256 "abc"                           → "task: file \"train.py\" has a bad sha256 \"abc\""
func checkJobFiles(files []JobFile) error {
	byFolded := make(map[string]string, len(files))
	for _, f := range files {
		if err := CheckJobPath(f.Path); err != nil {
			return err
		}
		if f.Size < 0 {
			return fmt.Errorf("task: file %q has negative size %d", f.Path, f.Size)
		}
		if b, err := hex.DecodeString(f.SHA256); err != nil || len(b) != sha256.Size {
			return fmt.Errorf("task: file %q has a bad sha256 %q", f.Path, f.SHA256)
		}
		folded := strings.ToLower(f.Path)
		if other, ok := byFolded[folded]; ok {
			if other == f.Path {
				return fmt.Errorf("task: file %q listed twice", f.Path)
			}
			return fmt.Errorf("task: files %q and %q differ only in case", other, f.Path)
		}
		byFolded[folded] = f.Path
	}
	return nil
}

// the receiver's list of a job's files to send, right after its yes
// for now always every file, since the receiver keeps nothing between attempts; a retry will ask only for missing ones
//
//	{"want":["train.py","data/MNIST/raw/train-images-idx3-ubyte"]}
type jobWant struct {
	Want []string `json:"want"`
}

// the receiver's half, after the yes: says which files to send
func WriteJobWant(w io.Writer, want []string) error {
	return writeTaskFrame(w, jobWireVersion, jobWant{Want: want})
}

// the sender's half, after the yes: reads which files to send, each one listed in the offer and only once
//
//	offer [train.py data/x.bin], want [data/x.bin train.py]   → [data/x.bin train.py]
//	want []                                                   → [], nothing to send
//	want [secret.txt]                                         → "task: wanted file \"secret.txt\" is not in the offer"
//	want [train.py train.py]                                  → "task: file \"train.py\" wanted twice"
func ReadJobWant(r io.Reader, files []JobFile) ([]string, error) {
	var msg jobWant
	if err := readTaskFrame(r, &msg); err != nil {
		return nil, err
	}
	offered := make(map[string]bool, len(files))
	for _, f := range files {
		offered[f.Path] = true
	}
	seen := make(map[string]bool, len(msg.Want))
	for _, p := range msg.Want {
		if !offered[p] {
			return nil, fmt.Errorf("task: wanted file %q is not in the offer", p)
		}
		if seen[p] {
			return nil, fmt.Errorf("task: file %q wanted twice", p)
		}
		seen[p] = true
	}
	return msg.Want, nil
}

// lists a job folder on the sender: every file to send, with its size and hash
// hidden files and folders (.git, .venv, .env) are skipped, since the receiver would refuse their names
//
//	$ edgegrid task send --dir ./mnist-job -- python train.py
//
//	mnist-job/
//	    train.py
//	    requirements.txt
//	    data/MNIST/raw/train-images-idx3-ubyte
//	    .venv/...                     skipped
//	    .env                          skipped
//	    → [data/MNIST/raw/train-images-idx3-ubyte requirements.txt train.py], each with size and sha256
//
//	data is a link to /mnt/datasets   → "task: data is a link or special file; links aren't sent, copy the files in"
//	a file named nul.txt              → "task: unsafe file path \"nul.txt\""
func ListJobFiles(dir string) ([]JobFile, error) {
	var files []JobFile
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		// a link would send whatever it points at, and skipping it quietly would break the run on the other side
		if !d.Type().IsRegular() {
			return fmt.Errorf("task: %s is a link or special file; links aren't sent, copy the files in", rel)
		}
		if err := CheckJobPath(rel); err != nil {
			return err
		}
		f, err := hashJobFile(path)
		if err != nil {
			return err
		}
		f.Path = rel
		files = append(files, f)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// reads a file once for its size and sha256
func hashJobFile(path string) (JobFile, error) {
	fh, err := os.Open(path)
	if err != nil {
		return JobFile{}, fmt.Errorf("task: hash %s: %w", filepath.Base(path), err)
	}
	defer fh.Close()
	h := sha256.New()
	n, err := io.Copy(h, fh)
	if err != nil {
		return JobFile{}, fmt.Errorf("task: hash %s: %w", filepath.Base(path), err)
	}
	return JobFile{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}
