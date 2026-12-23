package sabr

import (
	"math"
	"unicode/utf8"
)

const (
	maxProtobufFieldNumber = 536_870_911
	firstReservedFieldNum  = 19_000
	lastReservedFieldNum   = 19_999
	wireVarint             = 0
	wireLengthDelimited    = 2
	wireFixed32            = 5
)

func isValidProtobufFieldNumber(field uint64) bool {
	return field >= 1 && field <= maxProtobufFieldNumber &&
		(field < firstReservedFieldNum || field > lastReservedFieldNum)
}

type protoWriter struct {
	buf   []byte
	child *protoWriter
}

func (w *protoWriter) reset() {
	w.buf = w.buf[:0]
}

func (w *protoWriter) sub() *protoWriter {
	if w.child == nil {
		w.child = &protoWriter{buf: make([]byte, 0, 256)}
	} else {
		w.child.reset()
	}
	return w.child
}

func (w *protoWriter) tag(field int, wireType int) {
	if !isValidProtobufFieldNumber(uint64(field)) {
		panic("invalid protobuf field number")
	}
	w.varint(uint64(field)<<3 | uint64(wireType))
}

func (w *protoWriter) varint(v uint64) {
	for {
		if v&^uint64(0x7f) == 0 {
			w.buf = append(w.buf, byte(v))
			return
		}
		w.buf = append(w.buf, byte(v&0x7f|0x80))
		v >>= 7
	}
}

func (w *protoWriter) fixed32(v uint32) {
	w.buf = append(w.buf, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
}

func (w *protoWriter) int32(field, value int) {
	w.tag(field, wireVarint)
	w.varint(uint64(int64(value)))
}

func (w *protoWriter) int64(field int, value int64) {
	w.tag(field, wireVarint)
	w.varint(uint64(value))
}

func (w *protoWriter) bool(field int, value bool) {
	if value {
		w.int32(field, 1)
	} else {
		w.int32(field, 0)
	}
}

func (w *protoWriter) float32(field int, value float32) {
	w.tag(field, wireFixed32)
	w.fixed32(math.Float32bits(value))
}

func (w *protoWriter) bytes(field int, value []byte) {
	w.tag(field, wireLengthDelimited)
	w.varint(uint64(len(value)))
	w.buf = append(w.buf, value...)
}

func (w *protoWriter) string(field int, value string) {
	w.bytes(field, []byte(value))
}

func (w *protoWriter) message(field int, fn func(*protoWriter)) {
	ch := w.sub()
	fn(ch)
	w.bytes(field, ch.buf)
}

func (w *protoWriter) packedInt32(field int, emit func(func(int))) {
	ch := w.sub()
	emit(func(v int) {
		ch.varint(uint64(int64(v)))
	})
	w.bytes(field, ch.buf)
}

func (w *protoWriter) toBytes() []byte {
	out := make([]byte, len(w.buf))
	copy(out, w.buf)
	return out
}

type protoTag struct {
	raw uint64
}

func (t protoTag) field() int    { return int(t.raw >> 3) }
func (t protoTag) wireType() int { return int(t.raw & 7) }

func (t protoTag) requireWireType(expected int) error {
	if t.wireType() != expected {
		return &SabrError{Message: "unexpected protobuf wire type"}
	}
	return nil
}

type protoReader struct {
	data  []byte
	pos   int
	limit int
}

func newProtoReader(data []byte) *protoReader {
	return &protoReader{data: data, pos: 0, limit: len(data)}
}

func (r *protoReader) hasRemaining() bool {
	return r.pos < r.limit
}

func (r *protoReader) tag() (protoTag, error) {
	raw, err := r.varint()
	if err != nil {
		return protoTag{}, err
	}
	if !isValidProtobufFieldNumber(raw >> 3) {
		return protoTag{}, &SabrError{Message: "invalid protobuf field number"}
	}
	return protoTag{raw: raw}, nil
}

func (r *protoReader) varint() (uint64, error) {
	var result uint64
	var shift uint
	for i := 0; i < 10; i++ {
		if r.pos >= r.limit {
			return 0, &SabrError{Message: "truncated protobuf varint"}
		}
		b := r.data[r.pos]
		r.pos++
		if shift == 63 && ((b&0x7f) > 1 || (b&0x80) != 0) {
			return 0, &SabrError{Message: "protobuf varint overflows 64 bits"}
		}
		result |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return result, nil
		}
		shift += 7
	}
	return 0, &SabrError{Message: "protobuf varint is too long"}
}

func (r *protoReader) unsignedValue() (int64, error) {
	v, err := r.varint()
	if err != nil {
		return 0, err
	}
	if v > math.MaxInt64 {
		return 0, &SabrError{Message: "protobuf unsigned value exceeds int64"}
	}
	return int64(v), nil
}

func (r *protoReader) intValue(minVal, maxVal int) (int, error) {
	v, err := r.unsignedValue()
	if err != nil {
		return 0, err
	}
	if v < int64(minVal) || v > int64(maxVal) {
		return 0, &SabrError{Message: "protobuf unsigned value out of int32 range"}
	}
	return int(v), nil
}

func (r *protoReader) boolVal() (bool, error) {
	v, err := r.unsignedValue()
	if err != nil {
		return false, err
	}
	return v != 0, nil
}

func (r *protoReader) readLength(maxSize int) (int, error) {
	n, err := r.varint()
	if err != nil {
		return 0, err
	}
	if n > math.MaxInt32 || int(n) > maxSize {
		return 0, &SabrError{Message: "protobuf field exceeded size limit"}
	}
	end := r.pos + int(n)
	if end < r.pos || end > r.limit {
		return 0, &SabrError{Message: "truncated protobuf field"}
	}
	return int(n), nil
}

func (r *protoReader) bytesVal(maxSize int) ([]byte, error) {
	n, err := r.readLength(maxSize)
	if err != nil {
		return nil, err
	}
	out := make([]byte, n)
	copy(out, r.data[r.pos:r.pos+n])
	r.pos += n
	return out, nil
}

func (r *protoReader) slice(maxSize int) (*protoReader, error) {
	n, err := r.readLength(maxSize)
	if err != nil {
		return nil, err
	}
	sub := &protoReader{data: r.data, pos: r.pos, limit: r.pos + n}
	r.pos += n
	return sub, nil
}

func (r *protoReader) stringVal(maxSize int) (string, error) {
	n, err := r.readLength(maxSize)
	if err != nil {
		return "", err
	}
	s := decodeUTF8Replace(r.data[r.pos : r.pos+n])
	r.pos += n
	return s, nil
}

func decodeUTF8Replace(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	out := make([]byte, 0, len(b))
	for len(b) > 0 {
		rn, size := utf8.DecodeRune(b)
		out = utf8.AppendRune(out, rn)
		b = b[size:]
	}
	return string(out)
}

func (r *protoReader) skip(tag protoTag) error {
	switch tag.wireType() {
	case 0:
		_, err := r.varint()
		return err
	case 1:
		return r.advance(8)
	case 2:
		n, err := r.readLength(math.MaxInt32)
		if err != nil {
			return err
		}
		r.pos += n
		return nil
	case 5:
		return r.advance(4)
	default:
		return &SabrError{Message: "unsupported protobuf wire type"}
	}
}

func (r *protoReader) advance(n int) error {
	end := r.pos + n
	if end < r.pos || end > r.limit {
		return &SabrError{Message: "truncated protobuf field"}
	}
	r.pos = end
	return nil
}
