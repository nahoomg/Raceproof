package wire

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"testing"
)

func msgBytes(t byte, payload []byte) []byte {
	b := []byte{t, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(b[1:], uint32(len(payload)+4)) //nolint:gosec // test sizes are small
	return append(b, payload...)
}

func TestReadWriteMessage(t *testing.T) {
	in := bytes.Join([][]byte{
		msgBytes('Q', []byte("select 1\x00")),
		msgBytes('D', bytes.Repeat([]byte{7}, 100000)),
		msgBytes('S', nil),
	}, nil)
	r := bufio.NewReaderSize(bytes.NewReader(in), 64)
	var out bytes.Buffer
	var types []byte
	for {
		m, err := readMessage(r, decodeClient)
		if err != nil {
			break
		}
		types = append(types, m.Type)
		if m.Type == 'Q' {
			if sql, _ := cstring(m.Payload); sql != "select 1" {
				t.Fatalf("decoded %q", sql)
			}
		}
		if m.Type == 'D' && m.Payload != nil {
			t.Fatal("a DataRow was read into memory")
		}
		if err := writeMessage(&out, r, m); err != nil {
			t.Fatal(err)
		}
	}
	if string(types) != "QDS" || !bytes.Equal(out.Bytes(), in) {
		t.Fatalf("types %q, output equal: %v", types, bytes.Equal(out.Bytes(), in))
	}
}

func TestErrorSQLState(t *testing.T) {
	p := []byte("SERROR\x00C23505\x00Mduplicate\x00\x00")
	if got := errorSQLState(p); got != "23505" {
		t.Fatal(got)
	}
	if got := errorSQLState([]byte{'C'}); got != "" {
		t.Fatal(got)
	}
}

// FuzzReadMessage feeds random bytes through the reader and writer: they
// must never panic, and the bytes written must be exactly the bytes read.
func FuzzReadMessage(f *testing.F) {
	f.Add(msgBytes('Q', []byte("select 1\x00")), true)
	f.Add(append(msgBytes('E', []byte("SERROR\x00C22012\x00\x00")), msgBytes('Z', []byte{'I'})...), false)
	f.Add([]byte{'D', 0, 0, 0, 3}, true)
	f.Add([]byte{'D', 0, 0, 0, 9, 1, 2}, false)
	f.Fuzz(func(t *testing.T, in []byte, client bool) {
		decode := decodeServer
		if client {
			decode = decodeClient
		}
		r := bufio.NewReaderSize(bytes.NewReader(in), 16)
		var out bytes.Buffer
		for {
			m, err := readMessage(r, decode)
			if err != nil {
				break
			}
			if m.Payload != nil {
				// Exercise the decoders on whatever arrived.
				_, _ = cstring(m.Payload)
				_ = errorSQLState(m.Payload)
			}
			if err := writeMessage(&out, r, m); err != nil {
				break
			}
		}
		got := out.Bytes()
		if !bytes.HasPrefix(in, got) {
			t.Fatalf("output isn't a prefix of the input:\n in  %x\n out %x", in, got)
		}
		// Every complete message must have been passed on.
		complete := 0
		for rest := in; len(rest) >= 5; {
			l := int64(binary.BigEndian.Uint32(rest[1:5]))
			if l < 4 || int64(len(rest)) < 1+l {
				break
			}
			complete += int(1 + l)
			rest = rest[1+l:]
		}
		if len(got) < complete {
			t.Fatalf("passed on %d bytes, but %d bytes were complete messages", len(got), complete)
		}
	})
}
