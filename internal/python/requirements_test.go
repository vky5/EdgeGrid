package python

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writes body as a requirements.txt in a new folder and returns its path
func requirementsFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "requirements.txt")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestIndexArgs(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"cpu torch", "--extra-index-url https://download.pytorch.org/whl/cpu\ntorch\ntorchvision\n", "--extra-index-url https://download.pytorch.org/whl/cpu"},
		{"short -i", "-i https://pypi.example.com/simple\nsix\n", "--index-url https://pypi.example.com/simple"},
		{"with =", "--index-url=https://pypi.example.com/simple\n", "--index-url https://pypi.example.com/simple"},
		{"find-links", "-f https://example.com/wheels/\n", "--find-links https://example.com/wheels/"},
		{"two indexes, in order", "--index-url https://a.example.com/simple\n--extra-index-url https://b.example.com/simple\n",
			"--index-url https://a.example.com/simple --extra-index-url https://b.example.com/simple"},
		{"trailing comment", "--extra-index-url https://download.pytorch.org/whl/cpu  # CPU build\n", "--extra-index-url https://download.pytorch.org/whl/cpu"},
		{"continued line", "--extra-index-url \\\n  https://download.pytorch.org/whl/cpu\ntorch\n", "--extra-index-url https://download.pytorch.org/whl/cpu"},
		{"windows line ends", "--extra-index-url https://download.pytorch.org/whl/cpu\r\ntorch\r\n", "--extra-index-url https://download.pytorch.org/whl/cpu"},
		{"packages only", "torch==2.16.0 ; python_version >= \"3.10\"\nnumpy --hash=sha256:abc\n-r lib/reqs.txt\n", ""},
		{"commented out", "# --index-url http://not-used.example.com\ntorch\n", ""},
		{"url with # in it", "pkg @ https://example.com/pkg.whl#sha256=abc\n", ""},
	}
	for _, c := range cases {
		got, err := indexArgs(requirementsFile(t, c.body))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: got %q, want %q", c.name, strings.Join(got, " "), c.want)
		}
	}
}

func TestIndexArgsRefuses(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"http", "torch\n--index-url http://pypi.example.com/simple\n", "line 2: index http://pypi.example.com/simple must be an https:// address"},
		{"local folder", "--find-links ./wheels\n", "must be an https:// address"},
		{"no address", "--extra-index-url\n", "has no address"},
		{"extra words", "--extra-index-url https://a.example.com/simple https://b.example.com/simple\n", "unexpected"},
	}
	for _, c := range cases {
		_, err := indexArgs(requirementsFile(t, c.body))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
}
