// Package wire is the bytes of a job on the connection: the offer, the file list, the want list and the result answer.
package wire

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"

	"github.com/edgegrid/edgegrid/internal/blob"
)

// the version byte at the start of each job offer and want list
// 1 was the old tasks.json offer, which named a command on the receiver; it is no longer read
const wireVersion = 2

// the biggest job offer we read, 64 KB, so a peer can't make us allocate more
const maxJobSize = 64 * 1024

// a peer's job used a version this node doesn't speak, e.g. 1 from an old "job send hello", or 3
// the only read failure that still gets a refusal back; others get no answer
var ErrUnsupportedVersion = errors.New("job: unsupported version")

// what a sender offers a peer to run, as JSON on the wire
//
//	{"id":"a7d40e19-…","kind":"train-mnist",
//	 "run":["python","train.py"],"env":{"kind":"python","version":"3.12"},
//	 "files":[{"path":"train.py","size":4210,"sha256":"7c…"},{"path":"data/MNIST/raw/train-images-idx3-ubyte","size":47040016,"sha256":"3f…"}]}
//	    // edgegrid job send --dir ./mnist-job --kind train-mnist -- python train.py; the files come after the yes
type Job struct {
	ID string `json:"id"`
	// just its name in history and logs, e.g. train-mnist
	Kind string `json:"kind"`
	// the command, run in the folder its files land in
	Run []string `json:"run"`
	// the files, sent one by one after the receiver says yes and which ones it wants
	Files []File `json:"files,omitempty"`
	// what the receiver sets up before running the command; nil runs it as it is, with whatever the receiver has
	Env *Env `json:"env,omitempty"`
}

// the environment a job asks the receiver to set up, by kind; the receiver's handler for that kind reads the rest
//
//	{"kind":"python","version":"3.12"}   → Python 3.12 with the job's requirements.txt
//	{"kind":"rust","version":"1.80"}     → refused at the offer by a receiver with no rust handler
type Env struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
}

// builds a job with a new random ID, e.g. 3f2b8c1e-…, so nothing forgets to set one
func New(kind string, run []string) (*Job, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("job: generate id: %w", err)
	}
	return &Job{ID: id.String(), Kind: kind, Run: run}, nil
}

// checks the ID, kind, command and file list before accept ever sees them
// the error goes back to the sender as the refusal reason
//
//	ID: "",    Kind: "mnist"                   → "job: id is empty"
//	ID: "abc", Kind: "mnist"                   → "job: id is not a valid uuid: invalid UUID length: 3"
//	ID: "3f2b8c1e-…", Kind: ""                 → "job: kind is empty"
//	Run: [] or [""]                            → "job: run is empty"
//	Run: [python train.py], no files           → nil; the command may need nothing sent
//	Env: {"kind":"","version":"3.12"}          → "job: env kind is empty"; the kind and version themselves are checked by the receiver's handler
//	a bad file in Files                        → see checkFiles
func (t *Job) Validate() error {
	if t.ID == "" {
		return errors.New("job: id is empty")
	}
	if _, err := uuid.Parse(t.ID); err != nil {
		return fmt.Errorf("job: id is not a valid uuid: %w", err)
	}
	if t.Kind == "" {
		return errors.New("job: kind is empty")
	}
	if len(t.Run) == 0 || t.Run[0] == "" {
		return errors.New("job: run is empty")
	}
	if t.Env != nil && t.Env.Kind == "" {
		return errors.New("job: env kind is empty")
	}
	return checkFiles(t.Files)
}

// One job offer on the wire:
//
//	byte 0      version        (wireVersion)
//	bytes 1-4   length         big-endian, of the JSON body that follows
//	bytes 5-N   JSON body      {"id":"...","kind":"...","run":[...],"files":[...]}
//
// the version is outside the JSON, so a mismatch is caught before decoding a body we may not understand

// sends a job in the format above
func WriteJob(w io.Writer, t *Job) error {
	return writeJobFrame(w, t)
}

// reads one job, checking the version before the body
// and refusing an oversized length before making room for it
//
//	02 00 00 01 2c {"id":"a7d40e19-…","run":[…],…}         → the Job
//	01 …                                                    → "job: unsupported version: peer sent 1, this node speaks 2"
//	02 00 01 11 70 …                                        → "job: length 70000 exceeds max 65536"
func ReadJob(r io.Reader) (*Job, error) {
	var t Job
	if err := readJobFrame(r, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// writes one frame on a job connection: version byte, 4-byte length, JSON
func writeJobFrame(w io.Writer, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("job: encode: %w", err)
	}
	if len(body) > maxJobSize {
		return fmt.Errorf("job: %d bytes exceeds max %d", len(body), maxJobSize)
	}
	hdr := make([]byte, 5, 5+len(body))
	hdr[0] = wireVersion
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(body)))
	if _, err := w.Write(append(hdr, body...)); err != nil {
		return fmt.Errorf("job: write: %w", err)
	}
	return nil
}

// reads one frame written by writeJobFrame
func readJobFrame(r io.Reader, v any) error {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("job: read header: %w", err)
	}
	if hdr[0] != wireVersion {
		return fmt.Errorf("%w: peer sent %d, this node speaks %d", ErrUnsupportedVersion, hdr[0], wireVersion)
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > maxJobSize {
		return fmt.Errorf("job: length %d exceeds max %d", n, maxJobSize)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return fmt.Errorf("job: read body: %w", err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("job: decode: %w", err)
	}
	return nil
}

// the yes-or-no answer to an offer, the same as blob's, since a job refusal looks like a file refusal
func WriteVerdict(w io.Writer, refusal error) error { return blob.WriteVerdict(w, refusal) }
func ReadVerdict(r io.Reader) error                 { return blob.ReadVerdict(r) }

// what the sender gets back when a peer says no to a job
// e.g. "peer refused the transfer: this node is already running a job"
type RefusedError = blob.RefusedError

// sends a job and waits for the peer's yes or no
// a *RefusedError means the peer said no; any other error means the connection failed
//
//	nil                                                                   → bravo took it and is running it
//	*RefusedError "peer refused the transfer: this node is already running a job"
//	*RefusedError "peer refused the transfer: this node is not accepting jobs from you"
//	"blob: read verdict: EOF"                                             → bravo hung up without answering
func Offer(rw io.ReadWriter, t *Job) error {
	if err := WriteJob(rw, t); err != nil {
		return err
	}
	return ReadVerdict(rw)
}
