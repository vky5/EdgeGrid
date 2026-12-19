// Package task sends a task to a peer and gets back yes or no, and later the result.
package task

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"

	"github.com/edgegrid/edgegrid/internal/blob"
)

// the version byte at the start of each task offer and want list
// 1 was the old tasks.json offer, which named a command on the receiver; it is no longer read
const wireVersion = 2

// the biggest task offer we read, 64 KB, so a peer can't make us allocate more
const maxTaskSize = 64 * 1024

// a peer's task used a version this node doesn't speak, e.g. 1 from an old "task send hello", or 3
// the only read failure that still gets a refusal back; others get no answer
var ErrUnsupportedVersion = errors.New("task: unsupported version")

// what a sender offers a peer to run, as JSON on the wire
//
//	{"id":"a7d40e19-…","kind":"train-mnist",
//	 "run":["python","train.py"],
//	 "files":[{"path":"train.py","size":4210,"sha256":"7c…"},{"path":"data/MNIST/raw/train-images-idx3-ubyte","size":47040016,"sha256":"3f…"}]}
//	    // edgegrid task send --dir ./mnist-job --kind train-mnist -- python train.py; the files come after the yes
type Task struct {
	ID string `json:"id"`
	// just its name in history and logs, e.g. train-mnist
	Kind string `json:"kind"`
	// the command, run in the folder its files land in
	Run []string `json:"run"`
	// the files, sent one by one after the receiver says yes and which ones it wants
	Files []JobFile `json:"files,omitempty"`
}

// builds a task with a new random ID, e.g. 3f2b8c1e-…, so nothing forgets to set one
func New(kind string, run []string) (*Task, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("task: generate id: %w", err)
	}
	return &Task{ID: id.String(), Kind: kind, Run: run}, nil
}

// checks the ID, kind, command and file list before accept ever sees them
// the error goes back to the sender as the refusal reason
//
//	ID: "",    Kind: "mnist"                   → "task: id is empty"
//	ID: "abc", Kind: "mnist"                   → "task: id is not a valid uuid: invalid UUID length: 3"
//	ID: "3f2b8c1e-…", Kind: ""                 → "task: kind is empty"
//	Run: [] or [""]                            → "task: run is empty"
//	Run: [python train.py], no files           → nil; the command may need nothing sent
//	a bad file in Files                        → see checkJobFiles
func (t *Task) Validate() error {
	if t.ID == "" {
		return errors.New("task: id is empty")
	}
	if _, err := uuid.Parse(t.ID); err != nil {
		return fmt.Errorf("task: id is not a valid uuid: %w", err)
	}
	if t.Kind == "" {
		return errors.New("task: kind is empty")
	}
	if len(t.Run) == 0 || t.Run[0] == "" {
		return errors.New("task: run is empty")
	}
	return checkJobFiles(t.Files)
}

// One task offer on the wire:
//
//	byte 0      version        (wireVersion)
//	bytes 1-4   length         big-endian, of the JSON body that follows
//	bytes 5-N   JSON body      {"id":"...","kind":"...","run":[...],"files":[...]}
//
// the version is outside the JSON, so a mismatch is caught before decoding a body we may not understand

// sends a task in the format above
func WriteTask(w io.Writer, t *Task) error {
	return writeTaskFrame(w, t)
}

// reads one task, checking the version before the body
// and refusing an oversized length before making room for it
//
//	02 00 00 01 2c {"id":"a7d40e19-…","run":[…],…}         → the Task
//	01 …                                                    → "task: unsupported version: peer sent 1, this node speaks 2"
//	02 00 01 11 70 …                                        → "task: length 70000 exceeds max 65536"
func ReadTask(r io.Reader) (*Task, error) {
	var t Task
	if err := readTaskFrame(r, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// writes one frame on a task connection: version byte, 4-byte length, JSON
func writeTaskFrame(w io.Writer, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("task: encode: %w", err)
	}
	if len(body) > maxTaskSize {
		return fmt.Errorf("task: %d bytes exceeds max %d", len(body), maxTaskSize)
	}
	hdr := make([]byte, 5, 5+len(body))
	hdr[0] = wireVersion
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(body)))
	if _, err := w.Write(append(hdr, body...)); err != nil {
		return fmt.Errorf("task: write: %w", err)
	}
	return nil
}

// reads one frame written by writeTaskFrame
func readTaskFrame(r io.Reader, v any) error {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("task: read header: %w", err)
	}
	if hdr[0] != wireVersion {
		return fmt.Errorf("%w: peer sent %d, this node speaks %d", ErrUnsupportedVersion, hdr[0], wireVersion)
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > maxTaskSize {
		return fmt.Errorf("task: length %d exceeds max %d", n, maxTaskSize)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return fmt.Errorf("task: read body: %w", err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("task: decode: %w", err)
	}
	return nil
}

// the yes-or-no answer to an offer, the same as blob's, since a task refusal looks like a file refusal
func WriteVerdict(w io.Writer, refusal error) error { return blob.WriteVerdict(w, refusal) }
func ReadVerdict(r io.Reader) error                 { return blob.ReadVerdict(r) }

// what the sender gets back when a peer says no to a task
// e.g. "peer refused the transfer: this node is already running a task"
type RefusedError = blob.RefusedError

// sends a task and waits for the peer's yes or no
// a *RefusedError means the peer said no; any other error means the connection failed
//
//	nil                                                                   → bravo took it and is running it
//	*RefusedError "peer refused the transfer: this node is already running a task"
//	*RefusedError "peer refused the transfer: this node is not accepting jobs from you"
//	"blob: read verdict: EOF"                                             → bravo hung up without answering
func Offer(rw io.ReadWriter, t *Task) error {
	if err := WriteTask(rw, t); err != nil {
		return err
	}
	return ReadVerdict(rw)
}
