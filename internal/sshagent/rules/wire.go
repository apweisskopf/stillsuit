package rules

import "encoding/binary"

// reader reads the SSH wire format. After the first failure every read
// fails, so a parser can check ok once at the end.
type reader struct {
	b  []byte
	ok bool
}

func newReader(b []byte) *reader {
	return &reader{b: b, ok: true}
}

func (r *reader) byte() byte {
	if !r.ok || len(r.b) < 1 {
		r.ok = false
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *reader) uint32() uint32 {
	if !r.ok || len(r.b) < 4 {
		r.ok = false
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

// string reads a length-prefixed string. The result shares memory with
// the message.
func (r *reader) string() []byte {
	n := r.uint32()
	if !r.ok || uint64(len(r.b)) < uint64(n) {
		r.ok = false
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

// bool reads a byte that must be 0 or 1.
func (r *reader) bool() bool {
	v := r.byte()
	if v > 1 {
		r.ok = false
	}
	return v == 1
}

// done reports whether every read worked and nothing is left over.
func (r *reader) done() bool {
	return r.ok && len(r.b) == 0
}
