package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"testing"
)

func TestOfferAndClaimRoundTrip(t *testing.T) {
	dispatcher, target := net.Pipe()
	defer dispatcher.Close()
	defer target.Close()

	sent, err := New("noop", []string{"python", "train.py"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	go func() {
		_, err := ProcessJob(target, func(got *Job) error {
			if got.ID != sent.ID {
				t.Errorf("ProcessJob saw ID = %q, want %q", got.ID, sent.ID)
			}
			if got.Kind != "noop" {
				t.Errorf("ProcessJob saw Kind = %q, want noop", got.Kind)
			}
			if strings.Join(got.Run, " ") != "python train.py" {
				t.Errorf("ProcessJob saw Run = %q, want python train.py", got.Run)
			}
			return nil
		})
		if err != nil {
			t.Errorf("ProcessJob: %v", err)
		}
	}()

	if err := Offer(dispatcher, sent); err != nil {
		t.Fatalf("Offer: %v", err)
	}
}

func TestNewIDsDontCollide(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		tk, err := New("noop", []string{"true"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		id := tk.ID
		if seen[id] {
			t.Fatalf("New repeated id %q", id)
		}
		seen[id] = true
	}
}

func TestNewSetsAllFields(t *testing.T) {
	tk, err := New("noop", []string{"true"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if tk.ID == "" {
		t.Error("New left ID empty")
	}
	if tk.Kind != "noop" {
		t.Errorf("Kind = %q, want noop", tk.Kind)
	}
	if len(tk.Run) != 1 || tk.Run[0] != "true" {
		t.Errorf("Run = %q, want [true]", tk.Run)
	}
}

func TestValidateAcceptsAWellFormedJob(t *testing.T) {
	tk, err := New("noop", []string{"true"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := tk.Validate(); err != nil {
		t.Errorf("Validate rejected a well-formed job: %v", err)
	}
}

func TestValidateRejectsBadJobs(t *testing.T) {
	good, err := New("noop", []string{"true"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cases := []struct {
		name string
		tk   Job
	}{
		{"empty id", Job{ID: "", Kind: good.Kind, Run: good.Run}},
		{"malformed id", Job{ID: "not-a-uuid", Kind: good.Kind, Run: good.Run}},
		{"empty kind", Job{ID: good.ID, Kind: "", Run: good.Run}},
		{"no command", Job{ID: good.ID, Kind: good.Kind}},
		{"env with no kind", Job{ID: good.ID, Kind: good.Kind, Run: good.Run, Env: &Env{Version: "3.12"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := c.tk.Validate(); err == nil {
				t.Errorf("Validate accepted a job with %s", c.name)
			}
		})
	}
}

// a malformed job is refused before accept runs
// so the reason says what was wrong, not "busy" or whatever accept would say
func TestProcessJobRefusesAnInvalidJobWithoutCallingAccept(t *testing.T) {
	dispatcher, target := net.Pipe()
	defer dispatcher.Close()
	defer target.Close()

	acceptCalled := false
	go func() {
		_, _ = ProcessJob(target, func(*Job) error {
			acceptCalled = true
			return nil
		})
	}()

	err := Offer(dispatcher, &Job{ID: "", Kind: "noop"})
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Offer error = %v, want *RefusedError", err)
	}
	if !strings.Contains(refused.Reason, "id") {
		t.Errorf("refusal reason = %q, want it to mention id", refused.Reason)
	}
	if acceptCalled {
		t.Error("accept was called for a job that failed Validate")
	}
}

func TestProcessJobRefusalReachesTheOfferer(t *testing.T) {
	dispatcher, target := net.Pipe()
	defer dispatcher.Close()
	defer target.Close()

	// ProcessJob's return value isn't checked here
	// it is set after the verdict unblocks Offer, so checking it would race with the test ending
	go func() {
		_, _ = ProcessJob(target, func(*Job) error {
			return errors.New("busy")
		})
	}()

	sent, err := New("noop", []string{"true"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = Offer(dispatcher, sent)
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Offer error = %v, want *RefusedError", err)
	}
	if !strings.Contains(refused.Reason, "busy") {
		t.Errorf("refusal reason = %q, want it to mention busy", refused.Reason)
	}
}

// writes [version][length] like WriteJob, so a test can hand-build the body after it
func header(version byte, length uint32) []byte {
	hdr := make([]byte, 5)
	hdr[0] = version
	binary.BigEndian.PutUint32(hdr[1:5], length)
	return hdr
}

func TestReadJobRejectsOversizedLength(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(header(wireVersion, maxJobSize+1))

	if _, err := ReadJob(&buf); err == nil {
		t.Error("an oversized length was accepted")
	}
}

func TestReadJobRejectsGarbledBody(t *testing.T) {
	var buf bytes.Buffer
	body := []byte("not json")
	buf.Write(header(wireVersion, uint32(len(body))))
	buf.Write(body)

	if _, err := ReadJob(&buf); err == nil {
		t.Error("garbled JSON was accepted")
	}
}

func TestReadJobRejectsAWrongVersionBeforeReadingTheBody(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(header(wireVersion+1, maxJobSize*10)) // huge length, never read
	buf.WriteString("garbage that must never be touched")

	_, err := ReadJob(&buf)
	if !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("err = %v, want ErrUnsupportedVersion", err)
	}
}

// a wrong version is the one read failure that can still get an answer
// only the header was read, so the connection is still in a known place
func TestProcessJobRefusesAWrongVersionInsteadOfHanging(t *testing.T) {
	dispatcher, target := net.Pipe()
	defer dispatcher.Close()
	defer target.Close()

	go func() {
		_, _ = ProcessJob(target, func(*Job) error { return nil })
	}()

	// a header with the wrong version, written by hand
	// the body is never read, so this write waits until the deferred Close
	go func() {
		_, _ = dispatcher.Write(append(header(wireVersion+1, 2), []byte("{}")...))
	}()

	err := ReadVerdict(dispatcher)
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("ReadVerdict error = %v, want *RefusedError", err)
	}
	if !strings.Contains(refused.Reason, "version") {
		t.Errorf("refusal reason = %q, want it to mention version", refused.Reason)
	}
}
