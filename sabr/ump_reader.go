package sabr

import (
	"fmt"
	"math"
)

const (
	umpPartMediaHeader                = 20
	umpPartMedia                      = 21
	umpPartMediaEnd                   = 22
	umpPartNextRequestPolicy          = 35
	umpPartFormatInitMetadata         = 42
	umpPartSabrRedirect               = 43
	umpPartSabrError                  = 44
	umpPartReloadPlayerResponse       = 46
	umpPartSabrContextUpdate          = 57
	umpPartStreamProtectionStatus     = 58
	umpPartSabrContextSendingPolicy   = 59
	umpPartEndOfTrack                 = 62

	defaultMaxUmpPartSize   = 8 * 1024 * 1024
	umpDefaultBufferSize    = 8 * 1024
	umpMaxRetainedBufSize   = 128 * 1024
	umpMaxHeaderBytes       = 10
	umpMaxPendingBytes      = 16 * 1024 * 1024
	umpIncompleteVarint int64 = -1
)

type umpPart struct {
	typ  int
	data []byte
}

// umpReader incrementally parses YouTube's UMP framing using 1–5 byte
// prefix-coded varints (NOT LEB128).
type umpReader struct {
	maxPartSize        int
	maxPartSizeForType func(int) int
	buf                []byte
	start              int
	end                int
	streamPartType     int
	streamRemaining    int
}

func newUmpReader(maxPartSize int, maxForType func(int) int) *umpReader {
	if maxPartSize <= 0 {
		maxPartSize = defaultMaxUmpPartSize
	}
	if maxForType == nil {
		maxForType = func(int) int { return maxPartSize }
	}
	return &umpReader{
		maxPartSize:        maxPartSize,
		maxPartSizeForType: maxForType,
		streamPartType:     -1,
	}
}

func (u *umpReader) reset() {
	u.start = 0
	u.end = 0
	u.streamPartType = -1
	u.streamRemaining = 0
	if len(u.buf) > umpMaxRetainedBufSize {
		u.buf = nil
	}
}

func (u *umpReader) pendingSize() int {
	return u.end - u.start
}

func (u *umpReader) feed(chunk []byte) ([]umpPart, error) {
	var parts []umpPart
	err := u.feedStreaming(chunk, 0, len(chunk), -1,
		nil, nil, nil,
		func(typ int, data []byte) (bool, error) {
			cp := make([]byte, len(data))
			copy(cp, data)
			parts = append(parts, umpPart{typ: typ, data: cp})
			return true, nil
		})
	return parts, err
}

func (u *umpReader) feedStreaming(
	chunk []byte,
	offset, length int,
	streamPartType int,
	onStreamStart func(typ, size int) (bool, error),
	onStreamChunk func(data []byte) (bool, error),
	onStreamEnd func() (bool, error),
	onPart func(typ int, data []byte) (bool, error),
) error {
	if offset < 0 || length < 0 || offset > len(chunk)-length {
		return &SabrError{Message: "invalid UMP input range"}
	}
	chunkPos := offset
	chunkEnd := offset + length

	for {
		if u.streamPartType >= 0 {
			if u.streamRemaining == 0 {
				u.streamPartType = -1
				if onStreamEnd != nil {
					cont, err := onStreamEnd()
					if err != nil || !cont {
						return err
					}
				}
				continue
			}
			if u.pendingSize() > 0 {
				take := u.streamRemaining
				if p := u.pendingSize(); p < take {
					take = p
				}
				ps := u.start
				u.start += take
				if u.start == u.end {
					u.start, u.end = 0, 0
				}
				u.streamRemaining -= take
				if onStreamChunk != nil {
					cont, err := onStreamChunk(u.buf[ps : ps+take])
					if err != nil || !cont {
						return err
					}
				}
				if u.streamRemaining == 0 {
					u.streamPartType = -1
					if onStreamEnd != nil {
						cont, err := onStreamEnd()
						if err != nil || !cont {
							return err
						}
					}
				}
				continue
			}
			avail := chunkEnd - chunkPos
			if avail == 0 {
				return nil
			}
			take := u.streamRemaining
			if avail < take {
				take = avail
			}
			ps := chunkPos
			chunkPos += take
			u.streamRemaining -= take
			if onStreamChunk != nil {
				cont, err := onStreamChunk(chunk[ps : ps+take])
				if err != nil || !cont {
					return err
				}
			}
			if u.streamRemaining == 0 {
				u.streamPartType = -1
				if onStreamEnd != nil {
					cont, err := onStreamEnd()
					if err != nil || !cont {
						return err
					}
				}
			}
			continue
		}

		if u.pendingSize() == 0 {
			if chunkPos >= chunkEnd {
				return nil
			}
			typ, typeNext, ok, err := readUmpVarint(chunk, chunkPos, chunkEnd)
			if err != nil {
				return err
			}
			if !ok {
				return u.appendToBuf(chunk[chunkPos:chunkEnd])
			}
			size, sizeNext, ok, err := readUmpVarint(chunk, typeNext, chunkEnd)
			if err != nil {
				return err
			}
			if !ok {
				return u.appendToBuf(chunk[chunkPos:chunkEnd])
			}
			if err := u.validatePartSize(typ, size); err != nil {
				return err
			}
			if typ == streamPartType {
				chunkPos = sizeNext
				u.streamPartType = typ
				u.streamRemaining = size
				if onStreamStart != nil {
					cont, err := onStreamStart(typ, size)
					if err != nil || !cont {
						return err
					}
				}
				if size == 0 {
					u.streamPartType = -1
					if onStreamEnd != nil {
						cont, err := onStreamEnd()
						if err != nil || !cont {
							return err
						}
					}
				}
				continue
			}
			partEnd := int64(sizeNext) + int64(size)
			if partEnd <= int64(chunkEnd) {
				chunkPos = int(partEnd)
				if onPart != nil {
					cont, err := onPart(typ, chunk[sizeNext:partEnd])
					if err != nil || !cont {
						return err
					}
				}
				continue
			}
			return u.appendToBuf(chunk[chunkPos:chunkEnd])
		}

		typ, typeNext, ok, err := readUmpVarint(u.buf, u.start, u.end)
		if err != nil {
			return err
		}
		if !ok {
			if chunkPos >= chunkEnd {
				return nil
			}
			need := umpMaxHeaderBytes - min(u.pendingSize(), umpMaxHeaderBytes-1)
			take := min(need, chunkEnd-chunkPos)
			if err := u.appendToBuf(chunk[chunkPos : chunkPos+take]); err != nil {
				return err
			}
			chunkPos += take
			continue
		}
		size, sizeNext, ok, err := readUmpVarint(u.buf, typeNext, u.end)
		if err != nil {
			return err
		}
		if !ok {
			if chunkPos >= chunkEnd {
				return nil
			}
			need := umpMaxHeaderBytes - min(u.pendingSize(), umpMaxHeaderBytes-1)
			take := min(need, chunkEnd-chunkPos)
			if err := u.appendToBuf(chunk[chunkPos : chunkPos+take]); err != nil {
				return err
			}
			chunkPos += take
			continue
		}
		if err := u.validatePartSize(typ, size); err != nil {
			return err
		}
		if typ == streamPartType {
			u.start = sizeNext
			if u.start == u.end {
				u.start, u.end = 0, 0
			}
			u.streamPartType = typ
			u.streamRemaining = size
			if onStreamStart != nil {
				cont, err := onStreamStart(typ, size)
				if err != nil || !cont {
					return err
				}
			}
			if size == 0 {
				u.streamPartType = -1
				if onStreamEnd != nil {
					cont, err := onStreamEnd()
					if err != nil || !cont {
						return err
					}
				}
			}
			continue
		}
		partEnd := int64(sizeNext) + int64(size)
		if partEnd <= int64(u.end) {
			pe := int(partEnd)
			u.start = pe
			if u.start == u.end {
				u.start, u.end = 0, 0
			}
			if onPart != nil {
				cont, err := onPart(typ, u.buf[sizeNext:pe])
				if err != nil || !cont {
					return err
				}
			}
			continue
		}
		if chunkPos >= chunkEnd {
			return nil
		}
		needed := int(partEnd - int64(u.end))
		take := min(needed, chunkEnd-chunkPos)
		if err := u.appendToBuf(chunk[chunkPos : chunkPos+take]); err != nil {
			return err
		}
		chunkPos += take
	}
}

func (u *umpReader) finish() error {
	rem := u.pendingSize() + u.streamRemaining
	if rem > 0 || u.streamPartType >= 0 {
		return &SabrError{Message: fmt.Sprintf("truncated UMP response (%d bytes remain)", rem)}
	}
	return nil
}

func (u *umpReader) validatePartSize(typ, size int) error {
	limit := min(u.maxPartSize, u.maxPartSizeForType(typ))
	if size > limit {
		return &SabrError{Message: fmt.Sprintf("UMP part is too large: %d bytes", size)}
	}
	return nil
}

func (u *umpReader) appendToBuf(src []byte) error {
	if len(src) == 0 {
		return nil
	}
	if err := u.ensureCapacity(len(src)); err != nil {
		return err
	}
	copy(u.buf[u.end:], src)
	u.end += len(src)
	return nil
}

func (u *umpReader) ensureCapacity(extra int) error {
	req := int64(u.pendingSize()) + int64(extra)
	if req > umpMaxPendingBytes {
		return &SabrError{Message: "incomplete UMP part exceeded the pending byte limit"}
	}
	if len(u.buf)-u.end >= extra {
		return nil
	}
	if u.start > 0 && int64(len(u.buf)) >= req {
		p := u.pendingSize()
		copy(u.buf[0:], u.buf[u.start:u.end])
		u.start, u.end = 0, p
		return nil
	}
	base := max(len(u.buf), umpDefaultBufferSize)
	newCap := min(max(req, int64(base)*2), umpMaxPendingBytes)
	expanded := make([]byte, int(newCap))
	p := u.pendingSize()
	copy(expanded, u.buf[u.start:u.end])
	u.start, u.end = 0, p
	u.buf = expanded
	return nil
}

// readUmpVarint decodes YouTube's 1–5 byte prefix-coded UMP varint.
func readUmpVarint(data []byte, offset, limit int) (value int, nextOffset int, ok bool, err error) {
	if offset >= limit {
		return 0, offset, false, nil
	}
	first := int(data[offset])
	var byteLen int
	switch {
	case first < 0x80:
		byteLen = 1
	case first < 0xc0:
		byteLen = 2
	case first < 0xe0:
		byteLen = 3
	case first < 0xf0:
		byteLen = 4
	default:
		byteLen = 5
	}
	if limit-offset < byteLen {
		return 0, offset, false, nil
	}
	var v int64
	switch byteLen {
	case 1:
		v = int64(first)
	case 2:
		v = int64(first&0x3f) + 64*int64(data[offset+1])
	case 3:
		v = int64(first&0x1f) + 32*(int64(data[offset+1])+256*int64(data[offset+2]))
	case 4:
		v = int64(first&0x0f) + 16*(int64(data[offset+1])+256*(int64(data[offset+2])+256*int64(data[offset+3])))
	default:
		v = int64(data[offset+1]) + 256*(int64(data[offset+2])+256*(int64(data[offset+3])+256*int64(data[offset+4])))
	}
	if v < 0 || v > math.MaxInt32 {
		return 0, 0, false, &SabrError{Message: "UMP varint exceeds int32"}
	}
	return int(v), offset + byteLen, true, nil
}

// writeUmpVarint encodes a non-negative int32 using YouTube's prefix-coded UMP format (for tests).
func writeUmpVarint(v int) []byte {
	switch {
	case v < 0x80:
		return []byte{byte(v)}
	case v < 0x4000:
		return []byte{byte(0x80 | (v & 0x3f)), byte(v >> 6)}
	case v < 0x200000:
		return []byte{byte(0xc0 | (v & 0x1f)), byte(v >> 5), byte(v >> 13)}
	case v < 0x10000000:
		return []byte{byte(0xe0 | (v & 0x0f)), byte(v >> 4), byte(v >> 12), byte(v >> 20)}
	default:
		return []byte{0xf0, byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}
	}
}
