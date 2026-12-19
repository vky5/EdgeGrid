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
