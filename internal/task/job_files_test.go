package task

import (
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
