package sabr

import "math"

const (
	discardSentinel       = math.MaxInt32
	maxControlValueBytes  = 64 * 1024
	maxContextPolicyItems = 256
)

func encodeRequest(
	bootstrap Bootstrap,
	playerTimeMs int64,
	initialized bool,
	bufferedRanges []BufferedRange,
	playbackCookie []byte,
	contexts []Context,
	activeContextTypes map[int]struct{},
	mt mediaType,
	writer *protoWriter,
	poToken []byte,
) ([]byte, error) {
	var videoFormat FormatID
	var videoHeight int
	if mt == mediaTypeVideo {
		if bootstrap.SelectedVideoFormat == nil {
			return nil, &SabrError{Message: "SABR video format is not selected"}
		}
		if bootstrap.SelectedVideoHeight == nil {
			return nil, &SabrError{Message: "SABR video height is not selected"}
		}
		videoFormat = *bootstrap.SelectedVideoFormat
		videoHeight = *bootstrap.SelectedVideoHeight
	} else {
		videoFormat = bootstrap.DiscardVideoFormat
		videoHeight = bootstrap.DiscardVideoHeight
	}
	if writer == nil {
		writer = &protoWriter{buf: make([]byte, 0, 256)}
	}
	writer.reset()

	writer.message(1, func(m *protoWriter) {
		if videoHeight != 0 {
			m.int32(21, videoHeight)
		}
		if playerTimeMs != 0 {
			m.int64(28, playerTimeMs)
		}
		m.int32(34, 1)
		m.float32(35, 1.0)
		if mt == mediaTypeAudio {
			m.int32(40, 1)
		} else {
			m.int32(40, 2)
		}
		if bootstrap.IsDRC {
			m.bool(46, true)
		}
		if bootstrap.AudioTrackID != "" {
			m.string(69, bootstrap.AudioTrackID)
		}
	})

	if initialized {
		writer.message(2, func(m *protoWriter) {
			if mt == mediaTypeAudio {
				writeFormatID(m, bootstrap.AudioFormat)
			} else {
				writeFormatID(m, videoFormat)
			}
		})
	}
	writer.message(2, func(m *protoWriter) {
		if mt == mediaTypeAudio {
			writeFormatID(m, videoFormat)
		} else {
			writeFormatID(m, bootstrap.AudioFormat)
		}
	})
	for _, r := range bufferedRanges {
		rr := r
		writer.message(3, func(m *protoWriter) { writeBufferedRange(m, rr) })
	}
	writer.message(3, func(m *protoWriter) {
		if mt == mediaTypeAudio {
			writeDiscardRange(m, videoFormat)
		} else {
			writeDiscardRange(m, bootstrap.AudioFormat)
		}
	})
	writer.bytes(5, bootstrap.VideoPlaybackUstreamerConfig)
	writer.message(16, func(m *protoWriter) { writeFormatID(m, bootstrap.AudioFormat) })
	writer.message(17, func(m *protoWriter) { writeFormatID(m, videoFormat) })
	writer.message(19, func(m *protoWriter) {
		m.message(1, func(c *protoWriter) {
			c.int32(16, bootstrap.ClientName)
			c.string(17, bootstrap.ClientVersion)
		})
		if poToken != nil {
			m.bytes(2, poToken)
		}
		if playbackCookie != nil {
			m.bytes(3, playbackCookie)
		}
		for _, ctx := range contexts {
			if _, active := activeContextTypes[ctx.Type]; active {
				cc := ctx
				m.message(5, func(cm *protoWriter) {
					cm.int32(1, cc.Type)
					cm.bytes(2, cc.Value)
				})
			}
		}
		// Unconditionally emits field 19.6 (even when empty) matching upstream SabrProtoCodec.kt.
		m.packedInt32(6, func(emit func(int)) {
			for _, ctx := range contexts {
				if _, active := activeContextTypes[ctx.Type]; !active {
					emit(ctx.Type)
				}
			}
		})
	})
	return writer.toBytes(), nil
}

func writeFormatID(w *protoWriter, f FormatID) {
	w.int32(1, f.Itag)
	if f.LastModified != 0 {
		w.int64(2, f.LastModified)
	}
	if f.Xtags != "" {
		w.string(3, f.Xtags)
	}
}

func writeBufferedRange(w *protoWriter, r BufferedRange) {
	w.message(1, func(m *protoWriter) { writeFormatID(m, r.FormatID) })
	if r.StartTimeMs != 0 {
		w.int64(2, r.StartTimeMs)
	}
	w.int64(3, r.DurationMs)
	w.int32(4, r.StartSegmentIndex)
	w.int32(5, r.EndSegmentIndex)
	w.message(6, func(m *protoWriter) {
		if r.StartTimeMs != 0 {
			m.int64(1, r.StartTimeMs)
		}
		m.int64(2, r.DurationMs)
		m.int32(3, 1000)
	})
}

func writeDiscardRange(w *protoWriter, f FormatID) {
	w.message(1, func(m *protoWriter) { writeFormatID(m, f) })
	w.int64(3, discardSentinel)
	w.int32(4, discardSentinel)
	w.int32(5, discardSentinel)
	w.message(6, func(m *protoWriter) {
		m.int64(2, discardSentinel)
		m.int32(3, 1000)
	})
}

func decodeMediaHeader(data []byte) (MediaHeader, error) {
	r := newProtoReader(data)
	var h MediaHeader
	var hasTimeRange bool
	var startTicks, durTicks, timescale int64
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return MediaHeader{}, err
		}
		switch tag.field() {
		case 1:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.HeaderID, err = r.intValue(0, 255)
		case 2:
			if err := tag.requireWireType(2); err != nil {
				return MediaHeader{}, err
			}
			h.VideoID, err = r.stringVal(math.MaxInt32)
		case 3:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.FormatID.Itag, err = r.intValue(0, math.MaxInt32)
		case 4:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.FormatID.LastModified, err = r.unsignedValue()
		case 5:
			if err := tag.requireWireType(2); err != nil {
				return MediaHeader{}, err
			}
			h.FormatID.Xtags, err = r.stringVal(math.MaxInt32)
		case 6:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.StartRange, err = r.unsignedValue()
		case 7:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.CompressionAlgorithm, err = r.intValue(0, math.MaxInt32)
		case 8:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.IsInitSegment, err = r.boolVal()
		case 9:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.SequenceNumber, err = r.intValue(0, math.MaxInt32)
		case 11:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.StartMs, err = r.unsignedValue()
		case 12:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.DurationMs, err = r.unsignedValue()
		case 13:
			if err := tag.requireWireType(2); err != nil {
				return MediaHeader{}, err
			}
			var sub *protoReader
			sub, err = r.slice(math.MaxInt32)
			if err == nil {
				h.FormatID, err = decodeFormatID(sub, h.FormatID)
			}
		case 14:
			if err := tag.requireWireType(0); err != nil {
				return MediaHeader{}, err
			}
			h.ContentLength, err = r.unsignedValue()
		case 15:
			if err := tag.requireWireType(2); err != nil {
				return MediaHeader{}, err
			}
			hasTimeRange = true
			var sub *protoReader
			sub, err = r.slice(math.MaxInt32)
			for err == nil && sub.hasRemaining() {
				var st protoTag
				st, err = sub.tag()
				if err != nil {
					break
				}
				switch st.field() {
				case 1:
					if err = st.requireWireType(0); err == nil {
						startTicks, err = sub.unsignedValue()
					}
				case 2:
					if err = st.requireWireType(0); err == nil {
						durTicks, err = sub.unsignedValue()
					}
				case 3:
					if err = st.requireWireType(0); err == nil {
						var ts int
						ts, err = sub.intValue(1, math.MaxInt32)
						timescale = int64(ts)
					}
				default:
					err = sub.skip(st)
				}
			}
		default:
			err = r.skip(tag)
		}
		if err != nil {
			return MediaHeader{}, err
		}
	}
	if h.FormatID.Itag <= 0 {
		return MediaHeader{}, &SabrError{Message: "SABR media header has no format ID"}
	}
	if hasTimeRange && timescale > 0 {
		if h.StartMs == 0 {
			ms, err := ticksToMs(startTicks, timescale)
			if err != nil {
				return MediaHeader{}, err
			}
			h.StartMs = ms
		}
		if h.DurationMs == 0 {
			ms, err := ticksToMs(durTicks, timescale)
			if err != nil {
				return MediaHeader{}, err
			}
			h.DurationMs = ms
		}
	}
	return h, nil
}

func decodeFormatID(r *protoReader, prev FormatID) (FormatID, error) {
	f := prev
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return FormatID{}, err
		}
		switch tag.field() {
		case 1:
			if err := tag.requireWireType(0); err != nil {
				return FormatID{}, err
			}
			f.Itag, err = r.intValue(0, math.MaxInt32)
		case 2:
			if err := tag.requireWireType(0); err != nil {
				return FormatID{}, err
			}
			f.LastModified, err = r.unsignedValue()
		case 3:
			if err := tag.requireWireType(2); err != nil {
				return FormatID{}, err
			}
			f.Xtags, err = r.stringVal(math.MaxInt32)
		default:
			err = r.skip(tag)
		}
		if err != nil {
			return FormatID{}, err
		}
	}
	return f, nil
}

func decodeFormatInitialization(data []byte) (*FormatInitialization, error) {
	r := newProtoReader(data)
	var fid *FormatID
	var endTimeMs *int64
	var endSeg *int
	var durUnits, durScale *int64
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return nil, err
		}
		switch tag.field() {
		case 2:
			if err := tag.requireWireType(2); err != nil {
				return nil, err
			}
			sub, err := r.slice(math.MaxInt32)
			if err != nil {
				return nil, err
			}
			base := FormatID{}
			if fid != nil {
				base = *fid
			}
			next, err := decodeFormatID(sub, base)
			if err != nil {
				return nil, err
			}
			fid = &next
		case 3:
			if err := tag.requireWireType(0); err != nil {
				return nil, err
			}
			v, err := r.unsignedValue()
			if err != nil {
				return nil, err
			}
			endTimeMs = &v
		case 4:
			if err := tag.requireWireType(0); err != nil {
				return nil, err
			}
			v, err := r.intValue(0, math.MaxInt32)
			if err != nil {
				return nil, err
			}
			endSeg = &v
		case 9:
			if err := tag.requireWireType(0); err != nil {
				return nil, err
			}
			v, err := r.unsignedValue()
			if err != nil {
				return nil, err
			}
			durUnits = &v
		case 10:
			if err := tag.requireWireType(0); err != nil {
				return nil, err
			}
			v, err := r.intValue(1, math.MaxInt32)
			if err != nil {
				return nil, err
			}
			s := int64(v)
			durScale = &s
		default:
			if err := r.skip(tag); err != nil {
				return nil, err
			}
		}
	}
	if fid == nil {
		return nil, nil
	}
	var durationMs *int64
	if durUnits != nil && durScale != nil {
		ms, err := ticksToMs(*durUnits, *durScale)
		if err != nil {
			return nil, err
		}
		durationMs = &ms
	} else {
		durationMs = endTimeMs
	}
	return &FormatInitialization{
		FormatID:         *fid,
		EndTimeMs:        endTimeMs,
		EndSegmentNumber: endSeg,
		DurationMs:       durationMs,
	}, nil
}

func decodeNextRequestPolicy(data []byte) (NextRequestPolicyEvent, error) {
	r := newProtoReader(data)
	var ev NextRequestPolicyEvent
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return NextRequestPolicyEvent{}, err
		}
		switch tag.field() {
		case 1:
			if err = tag.requireWireType(0); err == nil {
				ev.TargetAudioReadaheadMs, err = r.unsignedValue()
			}
		case 3:
			if err = tag.requireWireType(0); err == nil {
				ev.MaxTimeSinceLastRequestMs, err = r.unsignedValue()
			}
		case 4:
			if err = tag.requireWireType(0); err == nil {
				ev.BackoffTimeMs, err = r.unsignedValue()
			}
		case 5:
			if err = tag.requireWireType(0); err == nil {
				ev.MinAudioReadaheadMs, err = r.unsignedValue()
			}
		case 7:
			if err = tag.requireWireType(2); err == nil {
				ev.PlaybackCookie, err = r.bytesVal(maxControlValueBytes)
			}
		default:
			err = r.skip(tag)
		}
		if err != nil {
			return NextRequestPolicyEvent{}, err
		}
	}
	return ev, nil
}

func decodeRedirect(data []byte) (string, bool, error) {
	r := newProtoReader(data)
	var u string
	var ok bool
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return "", false, err
		}
		if tag.field() == 1 {
			if err := tag.requireWireType(2); err != nil {
				return "", false, err
			}
			u, err = r.stringVal(math.MaxInt32)
			if err != nil {
				return "", false, err
			}
			ok = true
		} else {
			if err := r.skip(tag); err != nil {
				return "", false, err
			}
		}
	}
	return u, ok, nil
}

func decodeErrorEvent(data []byte) (ErrorEvent, error) {
	r := newProtoReader(data)
	var ev ErrorEvent
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return ErrorEvent{}, err
		}
		switch tag.field() {
		case 1:
			if err = tag.requireWireType(2); err == nil {
				ev.Type, err = r.stringVal(math.MaxInt32)
			}
		case 2:
			if err = tag.requireWireType(0); err == nil {
				ev.Code, err = r.intValue(0, math.MaxInt32)
			}
		default:
			err = r.skip(tag)
		}
		if err != nil {
			return ErrorEvent{}, err
		}
	}
	return ev, nil
}

func decodeContextUpdate(data []byte) (*Context, error) {
	r := newProtoReader(data)
	var ctx Context
	var hasVal bool
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return nil, err
		}
		switch tag.field() {
		case 1:
			if err = tag.requireWireType(0); err == nil {
				ctx.Type, err = r.intValue(0, math.MaxInt32)
			}
		case 3:
			if err = tag.requireWireType(2); err == nil {
				ctx.Value, err = r.bytesVal(maxControlValueBytes)
				hasVal = true
			}
		case 4:
			if err = tag.requireWireType(0); err == nil {
				ctx.SendByDefault, err = r.boolVal()
			}
		case 5:
			if err = tag.requireWireType(0); err == nil {
				ctx.WritePolicy, err = r.intValue(0, math.MaxInt32)
			}
		default:
			err = r.skip(tag)
		}
		if err != nil {
			return nil, err
		}
	}
	if !hasVal {
		return nil, nil
	}
	return &ctx, nil
}

func decodeStreamProtectionStatus(data []byte) (StreamProtectionStatusEvent, error) {
	r := newProtoReader(data)
	ev := StreamProtectionStatusEvent{MaxRetries: -1}
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return StreamProtectionStatusEvent{}, err
		}
		switch tag.field() {
		case 1:
			if err = tag.requireWireType(0); err == nil {
				ev.Status, err = r.intValue(0, math.MaxInt32)
			}
		case 2:
			if err = tag.requireWireType(0); err == nil {
				ev.MaxRetries, err = r.intValue(0, math.MaxInt32)
			}
		default:
			err = r.skip(tag)
		}
		if err != nil {
			return StreamProtectionStatusEvent{}, err
		}
	}
	return ev, nil
}

func decodeContextSendingPolicy(data []byte) (ContextSendingPolicyEvent, error) {
	r := newProtoReader(data)
	var ev ContextSendingPolicyEvent
	entryCount := 0
	for r.hasRemaining() {
		tag, err := r.tag()
		if err != nil {
			return ContextSendingPolicyEvent{}, err
		}
		var dst *[]int
		switch tag.field() {
		case 1:
			dst = &ev.Start
		case 2:
			dst = &ev.Stop
		case 3:
			dst = &ev.Discard
		}
		if dst == nil {
			if err := r.skip(tag); err != nil {
				return ContextSendingPolicyEvent{}, err
			}
			continue
		}
		if tag.wireType() == 2 {
			packed, err := r.slice(math.MaxInt32)
			if err != nil {
				return ContextSendingPolicyEvent{}, err
			}
			for packed.hasRemaining() {
				entryCount++
				if entryCount > maxContextPolicyItems {
					return ContextSendingPolicyEvent{}, &SabrError{Message: "SABR context policy exceeded the entry limit"}
				}
				v, err := packed.intValue(0, math.MaxInt32)
				if err != nil {
					return ContextSendingPolicyEvent{}, err
				}
				*dst = append(*dst, v)
			}
		} else {
			if err := tag.requireWireType(0); err != nil {
				return ContextSendingPolicyEvent{}, err
			}
			entryCount++
			if entryCount > maxContextPolicyItems {
				return ContextSendingPolicyEvent{}, &SabrError{Message: "SABR context policy exceeded the entry limit"}
			}
			v, err := r.intValue(0, math.MaxInt32)
			if err != nil {
				return ContextSendingPolicyEvent{}, err
			}
			*dst = append(*dst, v)
		}
	}
	return ev, nil
}

func ticksToMs(ticks, timescale int64) (int64, error) {
	wholeSec := ticks / timescale
	if wholeSec > math.MaxInt64/1000 {
		return 0, &SabrError{Message: "SABR time range exceeds supported duration"}
	}
	wholeMs := wholeSec * 1000
	fracMs := (ticks % timescale) * 1000 / timescale
	if fracMs > math.MaxInt64-wholeMs {
		return 0, &SabrError{Message: "SABR time range exceeds supported duration"}
	}
	return wholeMs + fracMs, nil
}
