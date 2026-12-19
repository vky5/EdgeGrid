package wire

import (
	"errors"
	"fmt"
	"io"
)

// decides whether to take one offered job
// nil accepts; an error refuses, and its text goes to the sender as the reason
// e.g. "this node is already running a job"
type AcceptFunc func(t *Job) error

// reads an offered job, asks accept whether to take it, and answers yes or no
// the receiving side of Offer
//
//	what arrives                  what the sender hears                                  returns
//	version 3 job                no: "job: unsupported version: peer sent 3, …"        nil, that error
//	broken JSON or short read     nothing, the connection just closes                    nil, read error
//	job with no kind             no: "job: kind is empty"                              nil, that error
//	accept says busy              no: "this node is already running a job"              nil, "job: refused: this node is already running a job"
//	accept says nil               yes                                                    the job
func ProcessJob(rw io.ReadWriter, accept AcceptFunc) (*Job, error) {
	t, err := ReadJob(rw)
	if err != nil {
		if errors.Is(err, ErrUnsupportedVersion) {
			_ = WriteVerdict(rw, err)
		}
		return nil, err
	}

	if err := t.Validate(); err != nil {
		_ = WriteVerdict(rw, err)
		return nil, err
	}

	if err := accept(t); err != nil {
		_ = WriteVerdict(rw, err)
		return nil, fmt.Errorf("job: refused: %w", err)
	}

	if err := WriteVerdict(rw, nil); err != nil {
		return nil, err
	}
	return t, nil
}
