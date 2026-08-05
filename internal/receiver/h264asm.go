package receiver

// h264Assembler reassembles H.264 RTP payloads into Annex-B NAL units.
//
// It replaces pion's codecs.H264Packet for this feed because that depacketizer
// never resets its FU-A fragment buffer when an RTP packet is lost: a dropped
// fragment leaves stale bytes behind, and the next FU-A start appends onto
// them. The resulting corrupt NALs make the ffmpeg decoder emit
// "decode_slice_header error" / "non-existing PPS referenced" / "left block
// unavailable" on every following frame, which stalls the camera feed at a few
// frames per second (observed ~5 fps on an ~240 KB/400 ms stream).
//
// This assembler tracks RTP sequence numbers and discards any partial FU-A
// assembly on a lost fragment or on a fresh start, so at most the frame
// containing the loss is corrupt and decoding recovers at the next keyframe.
type h264Assembler struct {
	fua    []byte
	lastSN uint16
	hasSN  bool
}

const (
	naluTypeMask   = 0x1f
	naluRefIdcMask = 0xe0
	fuAStartMask   = 0x80
	fuAEndMask     = 0x40
)

// unmarshal returns the Annex-B NAL assembled from one RTP H.264 payload, or
// nil when more fragments are needed or the unit had to be dropped.
func (a *h264Assembler) unmarshal(payload []byte, seq uint16) []byte {
	if len(payload) == 0 {
		return nil
	}
	// RTP sequence numbers advance by one per packet. A gap of more than one
	// means loss or reordering; any partially assembled FU-A unit is now
	// corrupt, so drop it before the next fragment appends onto stale data.
	if a.hasSN && uint16(seq-a.lastSN) > 1 {
		a.fua = nil
	}
	a.hasSN = true
	a.lastSN = seq

	typ := payload[0] & naluTypeMask
	switch {
	case typ > 0 && typ < 24:
		// Single NAL unit. If an FU-A unit was mid-assembly its end was lost;
		// discard the stale fragments so they never poison a later unit.
		a.fua = nil
		return annexbNal(payload)

	case typ == 24:
		// STAP-A: several NAL units packed into one RTP packet.
		a.fua = nil
		var out []byte
		off := 1
		for off+2 <= len(payload) {
			size := int(payload[off])<<8 | int(payload[off+1])
			off += 2
			if off+size > len(payload) {
				break
			}
			out = append(out, annexbNal(payload[off:off+size])...)
			off += size
		}
		return out

	case typ == 28:
		// FU-A: one NAL unit split across several RTP packets.
		if len(payload) < 2 {
			return nil
		}
		start := payload[1]&fuAStartMask != 0
		end := payload[1]&fuAEndMask != 0
		if start {
			// Fresh unit: drop any leftover fragments from an incomplete one.
			a.fua = a.fua[:0]
			a.fua = append(a.fua, payload[2:]...)
		} else if a.fua == nil {
			// Continuation without a start we ever saw: cannot reassemble.
			return nil
		} else {
			a.fua = append(a.fua, payload[2:]...)
		}
		if !end {
			return nil
		}
		nalu := make([]byte, 0, len(a.fua)+1)
		nalu = append(nalu, payload[0]&naluRefIdcMask|payload[1]&naluTypeMask)
		nalu = append(nalu, a.fua...)
		a.fua = nil
		return annexbNal(nalu)

	default:
		// Unhandled (FU-B 29, etc.): cannot reassemble without more state.
		a.fua = nil
		return nil
	}
}

// annexbNal prepends the 4-byte Annex-B start code the decoder expects.
func annexbNal(nalu []byte) []byte {
	out := make([]byte, 0, len(nalu)+4)
	out = append(out, 0x00, 0x00, 0x00, 0x01)
	out = append(out, nalu...)
	return out
}
