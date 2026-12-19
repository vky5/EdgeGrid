package profile

import (
	"os"
	"regexp"
	"testing"
)

var hostnameSuffixPattern = regexp.MustCompile(`^[0-9a-f]{4}$`)

func TestDefaultHostnameStableAcrossCalls(t *testing.T) {
	dir := t.TempDir()

	first := defaultHostname(dir)
	second := defaultHostname(dir)
	if first != second {
		t.Errorf("defaultHostname changed across calls for the same data dir: %q then %q", first, second)
	}

	base, _ := os.Hostname()
	suffix, ok := hostnameSuffix(t, first, base)
	if !ok {
		t.Fatalf("defaultHostname %q does not look like %q-<4 hex chars>", first, base)
	}
	if !hostnameSuffixPattern.MatchString(suffix) {
		t.Errorf("suffix %q is not 4 hex chars", suffix)
	}
}

// two data folders must not get the same hostname; that's what the suffix is for
func TestDefaultHostnameDiffersAcrossDataDirs(t *testing.T) {
	a := defaultHostname(t.TempDir())
	b := defaultHostname(t.TempDir())
	if a == b {
		t.Errorf("two independent data dirs produced the same hostname %q", a)
	}
}

// pulls the suffix out of "base-XXXX", e.g. "laptop-3f9a" gives "3f9a"
// returns ok=false on any other shape instead of panicking
func hostnameSuffix(t *testing.T, hostname, base string) (suffix string, ok bool) {
	t.Helper()
	prefix := base + "-"
	if len(hostname) <= len(prefix) || hostname[:len(prefix)] != prefix {
		return "", false
	}
	return hostname[len(prefix):], true
}

// --data-dir must win over the active profile, with no profile name attached
func TestResolveDataDirFlagWinsWithNoProfileName(t *testing.T) {
	dir, profile := resolveDataDir("/explicit/path")
	if dir != "/explicit/path" {
		t.Errorf("dir = %q, want the flag value untouched", dir)
	}
	if profile != "" {
		t.Errorf("profile = %q, want empty — a flag override isn't a profile", profile)
	}
}

// DATA_DIR must also win over the active profile, with no profile name attached
func TestResolveDataDirEnvWinsOverProfileWithNoProfileName(t *testing.T) {
	t.Setenv("DATA_DIR", "/env/path")
	dir, profile := resolveDataDir("")
	if dir != "/env/path" {
		t.Errorf("dir = %q, want DATA_DIR's value", dir)
	}
	if profile != "" {
		t.Errorf("profile = %q, want empty — an env override isn't a profile", profile)
	}
}

func TestJobCheckWorkersSetting(t *testing.T) {
	cases := map[string]int{"": 5, "3": 3, "0": 5, "-2": 5, "lots": 5}
	for value, want := range cases {
		t.Setenv("JOB_CHECK_WORKERS", value)
		if got := jobCheckWorkers(); got != want {
			t.Errorf("JOB_CHECK_WORKERS=%q: got %d, want %d", value, got, want)
		}
	}
}
