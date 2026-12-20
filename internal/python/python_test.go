package python

import "testing"

func TestCheckVersion(t *testing.T) {
	for _, v := range []string{"3.12", "3.9", "3.12.8", "3.13.10"} {
		if err := CheckVersion(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	// a command, a path, a flag, Python 2, no minor, nothing
	for _, v := range []string{"3.12; rm -rf ~", "../x", "--index-url=x", "2.7", "3", ""} {
		if err := CheckVersion(v); err == nil {
			t.Errorf("%q was accepted", v)
		}
	}
}
