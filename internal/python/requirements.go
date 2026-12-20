package python

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// the requirements.txt options that say where packages come from, with the uv flag each becomes
// uv run --with-requirements ignores these inside the file, so B passes them on uv's command line instead
var indexOptions = map[string]string{
	"--index-url":       "--index-url",
	"-i":                "--index-url",
	"--extra-index-url": "--extra-index-url",
	"--find-links":      "--find-links",
	"-f":                "--find-links",
}

// the uv flags for the package servers a requirements.txt names; every other line is left for uv to read from the file
// only the file itself is read, not files it pulls in with -r
//
//	--extra-index-url https://download.pytorch.org/whl/cpu   → [--extra-index-url https://download.pytorch.org/whl/cpu]
//	-i https://pypi.example.com/simple                       → [--index-url https://pypi.example.com/simple]
//	--find-links=https://example.com/wheels/                 → [--find-links https://example.com/wheels/]
//	torch, -r lib/reqs.txt, # a comment                      → nothing
//	--index-url http://pypi.example.com/simple               → `python env: requirements.txt line 1: index http://pypi.example.com/simple must be an https:// address`
func indexArgs(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("python env: %w", err)
	}
	var args []string
	for _, line := range joinedLines(string(data)) {
		fields := strings.Fields(stripComment(line.text))
		if len(fields) == 0 {
			continue
		}
		option, value, hasValue := strings.Cut(fields[0], "=")
		flag, ok := indexOptions[option]
		if !ok {
			continue
		}
		rest := fields[1:]
		if !hasValue {
			if len(rest) == 0 {
				return nil, fmt.Errorf("python env: requirements.txt line %d: %s has no address", line.number, option)
			}
			value, rest = rest[0], rest[1:]
		}
		if len(rest) > 0 {
			return nil, fmt.Errorf("python env: requirements.txt line %d: unexpected %q after %s", line.number, strings.Join(rest, " "), option)
		}
		if err := checkIndexURL(value); err != nil {
			return nil, fmt.Errorf("python env: requirements.txt line %d: %w", line.number, err)
		}
		args = append(args, flag, value)
	}
	return args, nil
}

// refuses a package server address that isn't https, so packages can't be changed on the way
//
//	https://download.pytorch.org/whl/cpu   → nil
//	http://pypi.example.com/simple, ./wheels, https://   → `index … must be an https:// address`
func checkIndexURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("index %s must be an https:// address", raw)
	}
	return nil
}

// one logical line of a requirements file, with the number of the line it starts on
type fileLine struct {
	number int
	text   string
}

// the file's lines with a trailing \ joined to the next, as pip reads them
//
//	"--extra-index-url \\\n  https://x/simple\ntorch"   → {1 "--extra-index-url   https://x/simple"}, {3 "torch"}
func joinedLines(data string) []fileLine {
	var lines []fileLine
	var cur strings.Builder
	start := 0
	for i, raw := range strings.Split(strings.ReplaceAll(data, "\r\n", "\n"), "\n") {
		if cur.Len() == 0 {
			start = i + 1
		}
		if before, ok := strings.CutSuffix(raw, `\`); ok {
			cur.WriteString(before)
			cur.WriteString(" ")
			continue
		}
		cur.WriteString(raw)
		lines = append(lines, fileLine{start, cur.String()})
		cur.Reset()
	}
	if cur.Len() > 0 {
		lines = append(lines, fileLine{start, cur.String()})
	}
	return lines
}

// the line without a comment: pip treats # as a comment at the start or after a space
//
//	"torch  # CPU build"   → "torch  "
//	"# just a note"        → ""
//	"pkg @ https://x/a#egg=pkg"   → unchanged, the # isn't after a space
func stripComment(line string) string {
	if strings.HasPrefix(line, "#") {
		return ""
	}
	for i := 1; i < len(line); i++ {
		if line[i] == '#' && (line[i-1] == ' ' || line[i-1] == '\t') {
			return line[:i]
		}
	}
	return line
}
