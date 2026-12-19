package blob

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const maxManifestSize = 64 << 20 // 64 MiB

// create the bytes in [length][body] format for the manifest
func WriteManifest(w io.Writer, m *Manifest) error {
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("blob: encode manifest: %w", err)
	}
	var prefix [4]byte
	binary.BigEndian.PutUint32(prefix[:], uint32(len(body))) // PutUint32 writes len of body in prefix
	if _, err := w.Write(prefix[:]); err != nil {
		return fmt.Errorf("blob: write manifest length: %w", err)
	}
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("blob: write manifest body: %w", err)
	}
	return nil
}

// ReadManifest reads the bytes and generate the manifest from those
func ReadManifest(r io.Reader) (*Manifest, error) {
	// io.Reader is an interface implemented by types that provide a stream
	// of bytes, such as *os.File and net.Conn.

	// Return a pointer to the Manifest we construct below.
	var prefix [4]byte // 4-byte array: [00][00][00][00]

	/*
	   Read() vs ReadFull()

	   Read() may return fewer bytes than requested. With TCP, for example,
	   we might ask for 4 bytes but receive only 2 in one Read() call.

	   ReadFull() keeps reading until the buffer is completely filled
	   (4 bytes here) or an error occurs.
	*/
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return nil, fmt.Errorf("blob: manifest length %w", err)
	}

	// Interpret the 4 bytes in prefix as a big-endian uint32.
	n := binary.BigEndian.Uint32(prefix[:])

	if n > maxManifestSize {
		return nil, fmt.Errorf(
			"blob: manifest length %d exceeds max %d",
			n,
			maxManifestSize,
		)
	}

	// Allocate a byte slice containing n bytes.
	body := make([]byte, n)

	// Read exactly n bytes into body.
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("blob: read manifest body: %w", err)
	}

	var m Manifest

	// Decode the JSON bytes in body into the Manifest struct.
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("blob: decode manifest: %w", err)
	}

	return &m, nil
}

// the receiver's yes or no to a manifest, sent before any chunk moves:
//
//	[1 byte: 0 accept, 1 refuse][2-byte reason length][reason bytes]
//
// without it a refusal is just a hang-up, which the sender can't tell from a crash
const (
	verdictAccept byte = 0
	verdictRefuse byte = 1
)

// the longest refusal reason we'll read, 1024 bytes, so a peer can't send us endless text
const maxReasonLen = 1024

// what the sender gets back when the receiver says no
// jobs use it too, so a job refusal also starts "peer refused the transfer"
//
//	RefusedError{Reason: "this node is not accepting files from you"}
//	    .Error() → "peer refused the transfer: this node is not accepting files from you"
//	RefusedError{Reason: "this node is already running a job"}
//	    .Error() → "peer refused the transfer: this node is already running a job"
//	RefusedError{Reason: ""}
//	    .Error() → "peer refused the transfer"
type RefusedError struct {
	Reason string
}

func (e *RefusedError) Error() string { // defining error so it can be used direclty for error
	if e.Reason == "" {
		return "peer refused the transfer"
	}
	return "peer refused the transfer: " + e.Reason
}

// sends the receiver's answer: nil means yes, an error means no
// the error text goes to the sender as the reason, so it must be safe to show them
func WriteVerdict(w io.Writer, refusal error) error {
	status, reason := verdictAccept, ""
	if refusal != nil {
		status, reason = verdictRefuse, refusal.Error()
		if len(reason) > maxReasonLen {
			reason = reason[:maxReasonLen]
		}
	}

	buf := make([]byte, 3, 3+len(reason)) // [1 byte for the result] [2 byte for length] [actual length]
	buf[0] = status
	binary.BigEndian.PutUint16(buf[1:3], uint16(len(reason)))
	buf = append(buf, reason...)

	if _, err := w.Write(buf); err != nil {
		return fmt.Errorf("blob: write verdict: %w", err)
	}
	return nil
}

// reads the receiver's answer: nil is yes, *RefusedError is no, any other error is a broken connection
func ReadVerdict(r io.Reader) error {
	var hdr [3]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("blob: read verdict: %w", err)
	}
	n := binary.BigEndian.Uint16(hdr[1:3])
	if n > maxReasonLen {
		return fmt.Errorf("blob: verdict reason length %d exceeds max %d", n, maxReasonLen)
	}
	reason := make([]byte, n)
	if _, err := io.ReadFull(r, reason); err != nil {
		return fmt.Errorf("blob: read verdict reason: %w", err)
	}

	switch hdr[0] {
	case verdictAccept:
		return nil
	case verdictRefuse:
		return &RefusedError{Reason: string(reason)}
	default:
		return errors.New("blob: unknown verdict status")
	}
}
