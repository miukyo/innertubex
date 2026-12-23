package sabr

import (
	"fmt"
	"sort"
	"strings"
)

const (
	initialSegmentCapacity      = 4 * 1024
	maxControlPartBytes         = 128 * 1024
	maxResponseHeaders          = 4_096
	compressionNone             = 0
	defaultMaxCollectedSegment  = 16 * 1024 * 1024
	defaultMaxPendingMediaBytes = 32 * 1024 * 1024
	defaultMaxResponseBytes     = int64(96) * 1024 * 1024
)

type umpEvent struct {
	mediaHeader     *MediaHeader
	segment         *Segment
	formatInit      *FormatInitialization
	hasFormatInit   bool
	nextPolicy      *NextRequestPolicyEvent
	redirect        *RedirectEvent
	contextUpdate   *Context
	contextPolicy   *ContextSendingPolicyEvent
	protection      *StreamProtectionStatusEvent
	sabrError       *ErrorEvent
	reloadPlayer    bool
	endOfTrack      bool
}

type pendingSegment struct {
	header        MediaHeader
	selected      bool
	collect       bool
	bytes         []byte
	byteCount     int64
	reservedBytes int64
}

type umpProcessor struct {
	reader                *umpReader
	shouldCollectMedia    func(MediaHeader) bool
	shouldDiscardMedia    func(MediaHeader) bool
	maxCollectedSegment   int
	maxPendingMediaBytes  int
	maxResponseBytes      int64
	maxResponseMediaBytes int64

	pendingSegments   map[int]*pendingSegment
	pendingMediaBytes int64
	responseBytes     int64
	responseMedia     int64
	headerCount       int
	terminalProtect   bool
	activeSegment     *pendingSegment
	expectHeaderID    bool
}

func newUmpProcessor(
	shouldCollect func(MediaHeader) bool,
	shouldDiscard func(MediaHeader) bool,
	maxResponseMedia int64,
) *umpProcessor {
	if shouldCollect == nil {
		shouldCollect = func(MediaHeader) bool { return true }
	}
	if shouldDiscard == nil {
		shouldDiscard = func(MediaHeader) bool { return false }
	}
	if maxResponseMedia <= 0 {
		maxResponseMedia = 64 * 1024 * 1024
	}
	return &umpProcessor{
		reader: newUmpReader(defaultMaxUmpPartSize, func(typ int) int {
			if typ == umpPartSabrContextUpdate || typ == umpPartNextRequestPolicy {
				return maxControlPartBytes
			}
			return defaultMaxUmpPartSize
		}),
		shouldCollectMedia:    shouldCollect,
		shouldDiscardMedia:    shouldDiscard,
		maxCollectedSegment:   defaultMaxCollectedSegment,
		maxPendingMediaBytes:  defaultMaxPendingMediaBytes,
		maxResponseBytes:      defaultMaxResponseBytes,
		maxResponseMediaBytes: maxResponseMedia,
		pendingSegments:       make(map[int]*pendingSegment),
	}
}

func (p *umpProcessor) resetForNextResponse() {
	p.reader.reset()
	clear(p.pendingSegments)
	p.pendingMediaBytes = 0
	p.responseBytes = 0
	p.responseMedia = 0
	p.headerCount = 0
	p.terminalProtect = false
	p.activeSegment = nil
	p.expectHeaderID = false
}

func (p *umpProcessor) feed(chunk []byte, onEvent func(umpEvent) error) error {
	if p.terminalProtect {
		return nil
	}
	if int64(len(chunk)) > p.maxResponseBytes-p.responseBytes {
		return &SabrError{Message: fmt.Sprintf("SABR response exceeded %d bytes", p.maxResponseBytes)}
	}
	p.responseBytes += int64(len(chunk))

	return p.reader.feedStreaming(
		chunk, 0, len(chunk), umpPartMedia,
		func(typ, size int) (bool, error) {
			if size == 0 {
				return false, &SabrError{Message: "empty UMP MEDIA part"}
			}
			p.activeSegment = nil
			p.expectHeaderID = true
			return true, nil
		},
		func(data []byte) (bool, error) {
			if err := p.appendMediaSlice(data); err != nil {
				return false, err
			}
			return true, nil
		},
		func() (bool, error) {
			p.activeSegment = nil
			p.expectHeaderID = false
			return true, nil
		},
		func(typ int, data []byte) (bool, error) {
			ev, hasEv, err := p.process(typ, data)
			if err != nil {
				return false, err
			}
			if hasEv {
				if err := onEvent(ev); err != nil {
					return false, err
				}
				if ev.protection != nil && ev.protection.Status >= protectionAttestationRequired {
					p.terminalProtect = true
				}
			}
			return !p.terminalProtect, nil
		},
	)
}

func (p *umpProcessor) finish() error {
	if p.terminalProtect {
		return nil
	}
	if err := p.reader.finish(); err != nil {
		return err
	}
	if len(p.pendingSegments) > 0 {
		ids := make([]int, 0, len(p.pendingSegments))
		for id := range p.pendingSegments {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = fmt.Sprintf("%d", id)
		}
		return &SabrError{Message: "SABR response ended with incomplete media headers: " + strings.Join(parts, ", ")}
	}
	return nil
}

func (p *umpProcessor) process(typ int, data []byte) (umpEvent, bool, error) {
	switch typ {
	case umpPartMediaHeader:
		p.headerCount++
		if p.headerCount > maxResponseHeaders {
			return umpEvent{}, false, &SabrError{Message: "SABR response exceeded the media header limit"}
		}
		h, err := decodeMediaHeader(data)
		if err != nil {
			return umpEvent{}, false, err
		}
		if _, dup := p.pendingSegments[h.HeaderID]; dup {
			return umpEvent{}, false, &SabrError{Message: fmt.Sprintf("duplicate SABR media header ID %d", h.HeaderID)}
		}
		selected := p.shouldCollectMedia(h)
		if selected && h.CompressionAlgorithm != compressionNone {
			return umpEvent{}, false, &SabrError{Message: fmt.Sprintf("unsupported compression %d for SABR media segment", h.CompressionAlgorithm)}
		}
		if selected && h.ContentLength > int64(p.maxCollectedSegment) {
			return umpEvent{}, false, &SabrError{Message: fmt.Sprintf("SABR segment is too large: %d bytes", h.ContentLength)}
		}
		p.pendingSegments[h.HeaderID] = &pendingSegment{
			header:   h,
			selected: selected,
			collect:  selected && !p.shouldDiscardMedia(h),
		}
		return umpEvent{mediaHeader: &h}, true, nil
	case umpPartMediaEnd:
		seg, err := p.finalizeMedia(data)
		if err != nil || seg == nil {
			return umpEvent{}, false, err
		}
		return umpEvent{segment: seg}, true, nil
	case umpPartFormatInitMetadata:
		fi, err := decodeFormatInitialization(data)
		if err != nil {
			return umpEvent{}, false, err
		}
		return umpEvent{formatInit: fi, hasFormatInit: true}, true, nil
	case umpPartNextRequestPolicy:
		pol, err := decodeNextRequestPolicy(data)
		if err != nil {
			return umpEvent{}, false, err
		}
		return umpEvent{nextPolicy: &pol}, true, nil
	case umpPartSabrRedirect:
		u, ok, err := decodeRedirect(data)
		if err != nil || !ok {
			return umpEvent{}, false, err
		}
		ev := RedirectEvent{URL: u}
		return umpEvent{redirect: &ev}, true, nil
	case umpPartSabrError:
		se, err := decodeErrorEvent(data)
		if err != nil {
			return umpEvent{}, false, err
		}
		return umpEvent{sabrError: &se}, true, nil
	case umpPartReloadPlayerResponse:
		return umpEvent{reloadPlayer: true}, true, nil
	case umpPartSabrContextUpdate:
		c, err := decodeContextUpdate(data)
		if err != nil || c == nil {
			return umpEvent{}, false, err
		}
		return umpEvent{contextUpdate: c}, true, nil
	case umpPartStreamProtectionStatus:
		sp, err := decodeStreamProtectionStatus(data)
		if err != nil {
			return umpEvent{}, false, err
		}
		return umpEvent{protection: &sp}, true, nil
	case umpPartSabrContextSendingPolicy:
		cp, err := decodeContextSendingPolicy(data)
		if err != nil {
			return umpEvent{}, false, err
		}
		return umpEvent{contextPolicy: &cp}, true, nil
	case umpPartEndOfTrack:
		return umpEvent{endOfTrack: true}, true, nil
	default:
		return umpEvent{}, false, nil
	}
}

func (p *umpProcessor) appendMediaSlice(data []byte) error {
	pos := 0
	if p.expectHeaderID {
		if pos >= len(data) {
			return nil
		}
		headerID := int(data[pos])
		pos++
		seg, ok := p.pendingSegments[headerID]
		if !ok {
			return &SabrError{Message: fmt.Sprintf("UMP MEDIA refers to unknown header ID %d", headerID)}
		}
		p.activeSegment = seg
		p.expectHeaderID = false
	}
	seg := p.activeSegment
	payload := data[pos:]
	if len(payload) == 0 {
		return nil
	}
	dstOff := int(seg.byteCount)
	seg.byteCount += int64(len(payload))
	if seg.header.ContentLength > 0 && seg.byteCount > seg.header.ContentLength {
		return &SabrError{Message: fmt.Sprintf("SABR segment %d exceeded its content length", seg.header.SequenceNumber)}
	}
	if seg.selected && seg.byteCount > int64(p.maxCollectedSegment) {
		return &SabrError{Message: fmt.Sprintf("SABR segment is too large: %d bytes", seg.byteCount)}
	}
	if !seg.collect {
		return nil
	}
	if seg.bytes == nil || int64(len(seg.bytes)) < seg.byteCount {
		var capacity int64
		if seg.header.ContentLength > 0 {
			capacity = seg.header.ContentLength
		} else {
			prev := int64(initialSegmentCapacity / 2)
			if seg.bytes != nil {
				prev = int64(len(seg.bytes))
			}
			capacity = min(max(seg.byteCount, prev*2), int64(p.maxCollectedSegment))
		}
		if err := p.reservePending(seg, capacity); err != nil {
			return err
		}
		expanded := make([]byte, int(capacity))
		if seg.bytes != nil {
			copy(expanded, seg.bytes[:dstOff])
		}
		prevCap := int64(len(seg.bytes))
		p.pendingMediaBytes -= prevCap
		seg.reservedBytes -= prevCap
		seg.bytes = expanded
	}
	copy(seg.bytes[dstOff:], payload)
	return nil
}

func (p *umpProcessor) reservePending(seg *pendingSegment, bytes int64) error {
	if p.pendingMediaBytes+bytes > int64(p.maxPendingMediaBytes) {
		return &SabrError{Message: fmt.Sprintf("SABR pending media exceeded %d bytes", p.maxPendingMediaBytes)}
	}
	p.pendingMediaBytes += bytes
	seg.reservedBytes += bytes
	return nil
}

func (p *umpProcessor) finalizeMedia(data []byte) (*Segment, error) {
	if len(data) == 0 {
		return nil, &SabrError{Message: "empty UMP MEDIA_END part"}
	}
	headerID := int(data[0])
	pending, ok := p.pendingSegments[headerID]
	if !ok {
		return nil, &SabrError{Message: fmt.Sprintf("UMP MEDIA_END refers to unknown header ID %d", headerID)}
	}
	delete(p.pendingSegments, headerID)
	if pending.header.ContentLength > 0 && pending.byteCount != pending.header.ContentLength {
		return nil, &SabrError{Message: fmt.Sprintf("SABR segment %d has %d bytes, expected %d",
			pending.header.SequenceNumber, pending.byteCount, pending.header.ContentLength)}
	}
	if !pending.selected {
		return nil, nil
	}
	if pending.byteCount == 0 {
		return nil, &SabrError{Message: "empty selected SABR media segment"}
	}
	if p.responseMedia > p.maxResponseMediaBytes-pending.byteCount {
		return nil, &SabrError{Message: "SABR response media exceeded the memory limit"}
	}
	p.responseMedia += pending.byteCount
	if !pending.collect {
		return nil, nil
	}
	size := int(pending.byteCount)
	var out []byte
	if len(pending.bytes) == size {
		out = pending.bytes
	} else {
		if err := p.reservePending(pending, int64(size)); err != nil {
			return nil, err
		}
		out = make([]byte, size)
		copy(out, pending.bytes[:size])
	}
	p.pendingMediaBytes -= pending.reservedBytes
	return &Segment{Header: pending.header, Data: out}, nil
}
