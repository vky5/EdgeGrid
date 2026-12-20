package job

import (
	"fmt"

	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/python"
)

// the environment kinds this node can set up, each with the check its version must pass
// a new kind, e.g. "rust", is one more line here plus its own package
var envKinds = map[string]func(version string) error{
	"python": python.CheckVersion,
}

// refuses an env this node can't set up; B runs it at the offer before any files move, A before sending
//
//	nil                                    → nil; the command runs as it is
//	{"kind":"python","version":"3.12"}     → nil
//	{"kind":"python","version":"3"}        → `python env: "3" is not a version like 3.12 or 3.12.8`
//	{"kind":"rust","version":"1.80"}       → `this edgegrid can't set up "rust" environments`
func CheckEnv(e *wire.Env) error {
	if e == nil {
		return nil
	}
	check, ok := envKinds[e.Kind]
	if !ok {
		return fmt.Errorf("this edgegrid can't set up %q environments", e.Kind)
	}
	return check(e.Version)
}
