package wire

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// maxDecoded is the largest payload the relay reads into memory to decode.
// Larger messages of a decoded type are streamed like any other and marked
// big. Postgres itself caps messages at 1 GiB.
const maxDecoded = 64 << 20

// message is one protocol message after startup: a type byte, an Int32
// length that includes itself, and a payload. Payload is nil when the message
// is streamed instead of decoded.
type message struct {
	Type    byte
	Len     int32
	Payload []byte
	Big     bool // a decoded type, but too large to read into memory
}

var errBadLength = errors.New("wire: message length out of range")

// readMessage reads a message header from r and, when decode(type) is true,
// its payload. The payload of any other message stays in r for writeMessage
// to stream.
func readMessage(r *bufio.Reader, decode func(byte) bool) (message, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return message{}, err
	}
	m := message{Type: hdr[0], Len: int32(binary.BigEndian.Uint32(hdr[1:]))} //nolint:gosec // the protocol's Int32 length
	if m.Len < 4 {
		return m, fmt.Errorf("%w: type %q length %d", errBadLength, m.Type, m.Len)
	}
	if decode(m.Type) {
		if m.Len-4 > maxDecoded {
			m.Big = true
			return m, nil
		}
		size := int64(m.Len) - 4
		if size <= 64<<10 {
			m.Payload = make([]byte, size)
			if _, err := io.ReadFull(r, m.Payload); err != nil {
				return m, err
			}
			return m, nil
		}
		// Grow with the data instead of trusting the length up front.
		var buf bytes.Buffer
		if _, err := io.CopyN(&buf, r, size); err != nil {
			return m, err
		}
		m.Payload = buf.Bytes()
	}
	return m, nil
}

// writeMessage writes m unchanged to w: the header, then either the decoded
// payload or the payload streamed from r.
func writeMessage(w io.Writer, r io.Reader, m message) error {
	var hdr [5]byte
	hdr[0] = m.Type
	binary.BigEndian.PutUint32(hdr[1:], uint32(m.Len)) //nolint:gosec // Len was checked to be at least 4
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if m.Payload != nil {
		_, err := w.Write(m.Payload)
		return err
	}
	_, err := io.CopyN(w, r, int64(m.Len)-4)
	return err
}

// cstring returns the NUL-terminated string at the start of b and the rest.
func cstring(b []byte) (string, []byte) {
	i := bytes.IndexByte(b, 0)
	if i < 0 {
		return string(b), nil
	}
	return string(b[:i]), b[i+1:]
}

// errorSQLState returns the SQLSTATE field (code 'C') of an ErrorResponse.
func errorSQLState(payload []byte) string {
	b := payload
	for len(b) > 0 && b[0] != 0 {
		code := b[0]
		var v string
		v, b = cstring(b[1:])
		if code == 'C' {
			return v
		}
	}
	return ""
}
