// Package python sets up the Python environment a job asks for, using EdgeGrid's own uv and the job's requirements.txt.
package python

import (
	"fmt"
	"regexp"
)

// what a Python version may look like: 3.12 or 3.12.8, so nothing else reaches uv's command line
var versionPattern = regexp.MustCompile(`^3\.[0-9]{1,2}(\.[0-9]{1,3})?$`)

// refuses a version that isn't 3.X or 3.X.Y
//
//	"3.12", "3.12.8"                    → nil
//	"3.12; rm -rf ~", "2.7", "3", ""    → `python env: "3" is not a version like 3.12 or 3.12.8`
func CheckVersion(version string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("python env: %q is not a version like 3.12 or 3.12.8", version)
	}
	return nil
}
