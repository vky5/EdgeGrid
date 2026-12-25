package dashboard

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-shellwords"

	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/python"
)

// the Python version offered when a folder has requirements.txt but no .python-version
const defaultPythonVersion = "3.12"

// what the Jobs tab learned about a folder: how big it is and which Python it seems to want
//
//	~/mnist-job       → 6 files, 52.4 MiB, requirements.txt, no .python-version → version "3.12"
//	~/pinned-job      → .python-version says 3.11.9                            → version "3.11.9"
//	~/scripts         → no requirements.txt, no .python-version                → version "" (no env)
//	~/mnist-job/train.py                                                         → err "drop the folder, not train.py"
type folderScan struct {
	path          string // the cleaned path that was read
	files         int
	bytes         int64
	hasReqs       bool   // requirements.txt at the top of the folder
	pythonVersion string // the version to pre-fill, "" for no env
	err           error
}

// the answer to a folder count started by scanFolderCmd
type folderScannedMsg folderScan

// reads a folder in the background, since a big one takes a while to count
func scanFolderCmd(path string) tea.Cmd {
	return func() tea.Msg { return folderScannedMsg(scanFolder(path)) }
}

func scanFolder(path string) folderScan {
	s := folderScan{path: path}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		s.err = fmt.Errorf("can't open %s: %w", path, err)
		return s
	case !info.IsDir():
		s.err = fmt.Errorf("drop the folder, not %s", filepath.Base(path))
		return s
	}
	files, err := wire.ListFiles(path)
	if err != nil {
		s.err = err
		return s
	}
	for _, f := range files {
		s.files++
		s.bytes += f.Size
		if f.Path == "requirements.txt" {
			s.hasReqs = true
		}
	}
	s.pythonVersion = defaultVersionFor(path, s.hasReqs)
	return s
}

// the version to pre-fill: the folder's .python-version, else 3.12 when it has requirements.txt, else none
// .python-version is the file uv and pyenv already use to pin a version, e.g. "3.11.9\n"
func defaultVersionFor(dir string, hasReqs bool) string {
	if b, err := os.ReadFile(filepath.Join(dir, ".python-version")); err == nil {
		if line, _, _ := strings.Cut(string(b), "\n"); strings.TrimSpace(line) != "" {
			return strings.TrimSpace(line)
		}
	}
	if hasReqs {
		return defaultPythonVersion
	}
	return ""
}

// turns what was dropped, pasted or typed into a plain path
//
//	'/home/me/my job'             → /home/me/my job
//	/home/me/my\ job              → /home/me/my job
//	file:///home/me/my%20job      → /home/me/my job    (some terminals drop a link, not a path)
//	~/mnist-job                   → /home/me/mnist-job
func cleanFolderPath(p string) string {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "file://") {
		if u, err := url.Parse(p); err == nil && u.Path != "" {
			p = u.Path
		}
	}
	return expandPath(p)
}

// the env for a typed version: nil for none, otherwise checked like the other node will
//
//	""      → nil, nil
//	"3.12"  → python 3.12
//	"3"     → `python env: "3" is not a version like 3.12 or 3.12.8`
func envFor(version string) (*wire.Env, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		return nil, nil
	}
	if err := python.CheckVersion(version); err != nil {
		return nil, err
	}
	return &wire.Env{Kind: "python", Version: version}, nil
}

// splits a typed command into words the way a shell would, quotes kept together
// the other node runs it with no shell, so pipes and the like are refused here rather than failing there
//
//	python train.py --epochs 10        → [python train.py --epochs 10]
//	python train.py --name "my run"    → [python train.py --name my run], "my run" as one word
//	python train.py | tee log.txt      → "no shell on the other node: …"
//	python train.py --name "my run     → "the command has an unclosed quote"
//	(empty)                            → "type the command to run, e.g. python train.py"
func splitCommand(line string) ([]string, error) {
	p := shellwords.NewParser()
	words, err := p.Parse(line)
	if err != nil {
		return nil, errors.New("the command has an unclosed quote")
	}
	if p.Position != -1 {
		return nil, errors.New("no shell on the other node: run one command, without | & ; > or <")
	}
	if len(words) == 0 {
		return nil, errors.New("type the command to run, e.g. python train.py")
	}
	return words, nil
}
