package job

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/edgegrid/edgegrid/internal/job/wire"
)

// an env this node can't set up is refused at the offer: nothing runs and the slot stays free
func TestHandlePeerRefusesAnEnvItCannotSetUp(t *testing.T) {
	cases := []struct {
		name string
		env  wire.Env
		want string
	}{
		{"unknown kind", wire.Env{Kind: "rust", Version: "1.80"}, `can't set up "rust" environments`},
		{"bad python version", wire.Env{Kind: "python", Version: "3"}, "not a version like 3.12"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, marker := nodeForJobs(t)
			trust(t, n, "friend")
			tk, src := testJob(t, n, "write")
			tk.Env = &c.env

			err := sendJob(t, n, "friend", tk, src, 0)
			var refused *wire.RefusedError
			if !errors.As(err, &refused) || !strings.Contains(refused.Reason, c.want) {
				t.Fatalf("err = %v, want a refusal saying %q", err, c.want)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the job ran after its env was refused")
			}
			if !n.jobSlot.TryClaim() {
				t.Error("a refused env left the slot claimed")
			}
		})
	}
}

func TestHandlePeerAcceptsAPythonEnv(t *testing.T) {
	n, _ := nodeForJobs(t)
	trust(t, n, "friend")
	tk, src := testJob(t, n, "noop")
	tk.Env = &wire.Env{Kind: "python", Version: "3.12"}

	if err := sendJob(t, n, "friend", tk, src, 0); err != nil {
		t.Fatalf("a python 3.12 env was refused: %v", err)
	}
}
