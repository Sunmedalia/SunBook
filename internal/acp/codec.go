// Package acp implements a native Agent Client Protocol (ACP) client speaking
// newline-delimited JSON-RPC 2.0 over stdio or multiplexed byte streams.
package acp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

const (
	// DefaultMaxMessageBytes bounds individual NDJSON messages to prevent
	// unbounded memory allocation from malformed or runaway agent output.
	DefaultMaxMessageBytes = 16 << 20 // 16 MiB
)

var (
	// ErrMessageTooLarge is returned when an inbound or outbound ACP frame exceeds MaxBytes.
	ErrMessageTooLarge = errors.New("acp message exceeds maximum size limit")
	// ErrInvalidUTF8 is returned when an inbound ACP frame contains invalid UTF-8 bytes.
	ErrInvalidUTF8 = errors.New("acp message is not valid UTF-8")
)

// NDJSONObjectCodec implements github.com/sourcegraph/jsonrpc2.ObjectCodec
// using strict single-line newline-delimited JSON (NDJSON) per the ACP transport spec.
type NDJSONObjectCodec struct {
	MaxBytes int
}

func (c NDJSONObjectCodec) limit() int {
	if c.MaxBytes <= 0 {
		return DefaultMaxMessageBytes
	}
	return c.MaxBytes
}

// WriteObject encodes v as a single compact JSON line terminated by '\n'.
func (c NDJSONObjectCodec) WriteObject(stream io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(raw)+1 > c.limit() {
		return fmt.Errorf("%w (%d bytes)", ErrMessageTooLarge, len(raw)+1)
	}
	if bytes.IndexByte(raw, '\n') >= 0 || bytes.IndexByte(raw, '\r') >= 0 {
		return errors.New("acp outbound frame contains embedded newline")
	}
	raw = append(raw, '\n')
	for len(raw) > 0 {
		n, err := stream.Write(raw)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		raw = raw[n:]
	}
	return nil
}

// ReadObject reads the next non-empty NDJSON line from stream and unmarshals it into v.
func (c NDJSONObjectCodec) ReadObject(stream *bufio.Reader, v any) error {
	maxBytes := c.limit()
	for {
		line, err := readBoundedLine(stream, maxBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			if errors.Is(err, io.EOF) {
				return io.EOF
			}
			continue
		}
		if !utf8.Valid(trimmed) {
			return ErrInvalidUTF8
		}
		if uerr := json.Unmarshal(trimmed, v); uerr != nil {
			return fmt.Errorf("decode acp message: %w", uerr)
		}
		return nil
	}
}

func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(out)+len(frag) > maxBytes {
			return nil, fmt.Errorf("%w (limit %d bytes)", ErrMessageTooLarge, maxBytes)
		}
		out = append(out, frag...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return out, err
	}
}
