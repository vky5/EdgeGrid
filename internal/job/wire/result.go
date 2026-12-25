package wire

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/edgegrid/edgegrid/internal/blob"
)

// the version byte at the start of each result message: ask, answer and want alike
// 3 added the files list and the want message
const resultWireVersion = 3

// the biggest result message, 256 KB
// 64 KB of output grows to about 87 KB as base64 in the JSON; the rest is room for the files list,
// about 1,500 files at roughly 110 bytes each
const maxResultSize = 256 * 1024

// how long the node that ran a job keeps its result for the sender, a week
// the sender stops asking after the same time
const ResultRetention = 7 * 24 * time.Hour

// how a job stands, as reported by the node running it
type ResultStatus string

const (
	StatusRunning ResultStatus = "running"
	StatusDone    ResultStatus = "done"
	// the job itself broke, so sending it again won't help
	StatusFailed ResultStatus = "failed"
	// no result and not the job's fault, so sending it again makes sense
	StatusLost ResultStatus = "lost"
)

// the reason given for a job the node can't show you, whether it never existed or is someone else's
const NoRecord = "no record of this job"

func (s ResultStatus) valid() bool {
	switch s {
	case StatusRunning, StatusDone, StatusFailed, StatusLost:
		return true
	}
	return false
}

// whether the sender can stop asking: the run ended, or never will
func (s ResultStatus) Finished() bool { return s != StatusRunning }

// asks the node that ran a job how it went, e.g. {"job_id":"3f2b8c1e-…"}
type ResultRequest struct {
	JobID string `json:"job_id"`
}

// the answer from the node that ran the job
// Output and Files are set only for done, Error only for failed and lost
//
//	{"status":"running"}                                      // still going, ask again later
//	{"status":"running","stage":"setting up python 3.12","stage_seconds":372}
//	                                                          // building the env for 6m12s; an older node sends no stage
//	{"status":"done","output":"aGVsbG8gd29ybGQK"}             // kind hello printed "hello world\n" (base64 on the wire)
//	{"status":"done","output":"ZXBvY2ggMTAgbG9zcyAwLjAyMQo=", // train printed "epoch 10 loss 0.021\n" and left two files
//	 "files":[{"name":"model.pt","size":10485760,"sha256":"9f2c41…"},
//	          {"name":"metrics.json","size":812,"sha256":"a1b05d…"}]}
//	{"status":"failed","error":"[sh -c echo boom \u003e\u00262; exit 3]: exit status 3 (stderr: \"boom\\n\")"}
//	                                                          kind fail exited 3; Go's JSON escapes > and & as \u003e \u0026
//	{"status":"lost","error":"node restarted"}                // bravo restarted mid-run
//	{"status":"lost","error":"no record of this job"}        // pruned after a week, never existed, or someone else's
type ResultResponse struct {
	Status ResultStatus `json:"status"`
	Output []byte       `json:"output,omitempty"`
	Error  string       `json:"error,omitempty"`
	Files  []ResultFile `json:"files,omitempty"`

	// what a running job is doing and for how long, e.g. "running python train.py" for 95 seconds
	// seconds rather than a clock time, since the two machines' clocks can differ
	Stage        string `json:"stage,omitempty"`
	StageSeconds int    `json:"stage_seconds,omitempty"`
}

// nil for a successful run, otherwise why the job gave no output
//
//	Status: "done", Output: "hello world\n"          → nil
//	Status: "running"                               → "job is still running"
//	Status: "failed", Error: ""                     → "job failed"
//	Status: "failed", Error: "[sh -c echo boom >&2; exit 3]: exit status 3 (stderr: \"boom\\n\")"
//	                                                → "job failed: [sh -c echo boom >&2; exit 3]: …"
//	Status: "lost", Error: "no record of this job" → "job lost: no record of this job"
func (r ResultResponse) Err() error {
	switch r.Status {
	case StatusDone:
		return nil
	case StatusRunning:
		return errors.New("job is still running")
	}
	if r.Error == "" {
		return fmt.Errorf("job %s", r.Status)
	}
	return fmt.Errorf("job %s: %s", r.Status, r.Error)
}

// One result exchange on the wire, after the hello (intent "result") has gone
// both ways on the same TCP connection. Two frames, one each direction:
//
//	dispatcher -> executor   request
//	executor   -> dispatcher response
//
// a done response that lists files can go on with a want frame and the files themselves, see result_files.go
//
// Each frame is laid out the same way:
//
//	byte 0      version        (resultWireVersion)
//	bytes 1-4   length         big-endian, of the JSON body that follows
//	bytes 5-N   JSON body
//
// request body:
//
//	{"job_id":"<uuid>"}
//
// response body (output is base64, as encoding/json does for []byte):
//
//	{"status":"running|done|failed|lost",
//	 "output":"<base64>",   only when done, at most 64KB before encoding
//	 "error":"<text>",      only when failed or lost
//	 "files":[{"name","size","sha256"}, …],   only when done and the run left files
//	 "stage":"<text>", "stage_seconds":<n>}   only when running, and only from nodes that report it
//
// a missing job and someone else's both get lost with NoRecord, so a peer can't guess IDs

// sends one result message in the format above
func writeResultFrame(w io.Writer, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("job: encode result frame: %w", err)
	}
	if len(body) > maxResultSize {
		return fmt.Errorf("job: result frame %d bytes exceeds max %d", len(body), maxResultSize)
	}
	frame := make([]byte, 5, 5+len(body))
	frame[0] = resultWireVersion
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(body)))
	if _, err := w.Write(append(frame, body...)); err != nil {
		return fmt.Errorf("job: write result frame: %w", err)
	}
	return nil
}

func readResultFrame(r io.Reader, v any) error {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("job: read result header: %w", err)
	}
	if hdr[0] != resultWireVersion {
		return fmt.Errorf("%w: peer sent %d, this node speaks %d", ErrUnsupportedVersion, hdr[0], resultWireVersion)
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > maxResultSize {
		return fmt.Errorf("job: result length %d exceeds max %d", n, maxResultSize)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return fmt.Errorf("job: read result body: %w", err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("job: decode result frame: %w", err)
	}
	return nil
}

// asks the peer how a job went and reads the answer
// an error means the connection failed; a job the peer doesn't know comes back as lost
//
//	peer answers {"status":"done","output":"aGVsbG8gd29ybGQK"}   → ResultResponse{Status: "done", Output: "hello world\n"}, nil
//	peer answers {"status":"lost","error":"node restarted"}     → ResultResponse{Status: "lost", …}, nil; not a Go error
//	peer answers {"status":"paused"}                            → "job: peer sent unknown result status \"paused\""
//	peer answers with version 1                                 → "job: unsupported version: peer sent 1, this node speaks 2"
func AskResult(rw io.ReadWriter, jobID string) (ResultResponse, error) {
	if err := writeResultFrame(rw, ResultRequest{JobID: jobID}); err != nil {
		return ResultResponse{}, err
	}
	var resp ResultResponse
	if err := readResultFrame(rw, &resp); err != nil {
		return ResultResponse{}, err
	}
	if !resp.Status.valid() {
		return ResultResponse{}, fmt.Errorf("job: peer sent unknown result status %q", resp.Status)
	}
	return resp, nil
}

// reads one ask, answers it from lookup, then sends any files the asker wants
// lookup also gives the folder holding that job's files
// a job ID that isn't a valid ID is answered as lost without calling lookup
//
//	{"job_id":"3f2b8c1e-9a4d-4c71-b2e5-7d1f0a6c9e38"}   → whatever lookup returns, e.g. {"status":"running"}
//	{"job_id":"a7d40e19-…"}, done with [model.pt]     → the answer, then model.pt if the asker wants it
//	{"job_id":"../../etc/passwd"}                     → {"status":"lost","error":"no record of this job"}, lookup not called
func ServeResult(rw io.ReadWriter, lookup func(jobID string) (ResultResponse, string), onProgress blob.ProgressFunc) error {
	var req ResultRequest
	if err := readResultFrame(rw, &req); err != nil {
		return err
	}
	resp := ResultResponse{Status: StatusLost, Error: NoRecord}
	var dir string
	if _, err := uuid.Parse(req.JobID); err == nil {
		resp, dir = lookup(req.JobID)
	}
	if err := writeResultFrame(rw, resp); err != nil {
		return err
	}
	if resp.Status != StatusDone || len(resp.Files) == 0 {
		return nil
	}
	return serveFiles(rw, resp.Files, dir, onProgress)
}
