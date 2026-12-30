package winapi

import "encoding/binary"

var imaIndexTable = [16]int{
	-1, -1, -1, -1, 2, 4, 6, 8,
	-1, -1, -1, -1, 2, 4, 6, 8,
}

var imaStepTable = [89]int{
	7, 8, 9, 10, 11, 12, 13, 14, 16, 17,
	19, 21, 23, 25, 28, 31, 34, 37, 41, 45,
	50, 55, 60, 66, 73, 80, 88, 97, 107, 118,
	130, 143, 157, 173, 190, 209, 230, 253, 279, 307,
	337, 371, 408, 449, 494, 544, 598, 658, 724, 796,
	876, 963, 1060, 1166, 1282, 1411, 1552, 1707, 1878, 2066,
	2272, 2499, 2749, 3024, 3327, 3660, 4026, 4428, 4871, 5358,
	5894, 6484, 7132, 7845, 8630, 9493, 10442, 11487, 12635, 13899,
	15289, 16818, 18500, 20350, 22385, 24623, 27086, 29794, 32767,
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// EncodeIMAADPCMPacket compresses interleaved 16-bit PCM samples (~4:1 ratio) into a self-contained
// stateless 0x04 system-audio packet so individual UDP drops never cause decoder drift:
//   [0]      0x04 (system audio)
//   [1..3]   uint16 BE sampleRate / 100
//   [3]      (1 << 4) | (channels & 0x0F)   (codec=1 = IMA-ADPCM)
//   [4..6]   uint16 BE frames (number of audio sample frames per channel)
//   For each channel c in 0..channels-1:
//     [+0..2] int16 LE initial sample (frame 0)
//     [+2]    uint8    initial step index (0..88)
//   Followed by packed 4-bit nibbles for frames 1..frames-1, interleaved per frame (ch0, ch1, ...):
//     low nibble = first nibble, high nibble = second nibble.
func EncodeIMAADPCMPacket(samples []int16, frames, channels int, srCode uint16) []byte {
	if frames <= 0 || (channels != 1 && channels != 2) || len(samples) < frames*channels {
		return nil
	}
	remNibbles := (frames - 1) * channels
	nibbleBytes := (remNibbles + 1) / 2
	hdrSize := 6 + channels*3
	pkt := make([]byte, hdrSize+nibbleBytes)
	pkt[0] = 0x04
	binary.BigEndian.PutUint16(pkt[1:3], srCode)
	pkt[3] = byte(0x10 | (channels & 0x0F))
	binary.BigEndian.PutUint16(pkt[4:6], uint16(frames))

	var pred [2]int
	var idx [2]int
	for c := 0; c < channels; c++ {
		s0 := int(samples[c])
		pred[c] = s0
		// Choose initial step index from first delta to avoid transient distortion on loud attacks
		if frames > 1 {
			d := int(samples[channels+c]) - s0
			if d < 0 {
				d = -d
			}
			best := 0
			for best < 88 && imaStepTable[best] < d/2 {
				best++
			}
			idx[c] = best
		}
		off := 6 + c*3
		binary.LittleEndian.PutUint16(pkt[off:off+2], uint16(int16(pred[c])))
		pkt[off+2] = byte(idx[c])
	}

	outPos := hdrSize
	lowHalf := true
	var curByte byte

	for f := 1; f < frames; f++ {
		base := f * channels
		for c := 0; c < channels; c++ {
			step := imaStepTable[idx[c]]
			diff := int(samples[base+c]) - pred[c]
			var code int
			if diff < 0 {
				code = 8
				diff = -diff
			}
			vpdiff := step >> 3
			if diff >= step {
				code |= 4
				diff -= step
				vpdiff += step
			}
			step >>= 1
			if diff >= step {
				code |= 2
				diff -= step
				vpdiff += step
			}
			step >>= 1
			if diff >= step {
				code |= 1
				vpdiff += step
			}
			if (code & 8) != 0 {
				pred[c] = clampInt(pred[c]-vpdiff, -32768, 32767)
			} else {
				pred[c] = clampInt(pred[c]+vpdiff, -32768, 32767)
			}
			idx[c] = clampInt(idx[c]+imaIndexTable[code], 0, 88)

			if lowHalf {
				curByte = byte(code & 0x0F)
				lowHalf = false
			} else {
				curByte |= byte((code & 0x0F) << 4)
				pkt[outPos] = curByte
				outPos++
				lowHalf = true
			}
		}
	}
	if !lowHalf {
		pkt[outPos] = curByte
	}
	return pkt
}

// DecodeIMAADPCMPacket decodes a 0x04 IMA-ADPCM packet back to interleaved int16 PCM samples.
func DecodeIMAADPCMPacket(pkt []byte) (samples []int16, frames int, channels int, sampleRate int, ok bool) {
	if len(pkt) < 9 || pkt[0] != 0x04 || (pkt[3]>>4) != 1 {
		return nil, 0, 0, 0, false
	}
	sampleRate = int(binary.BigEndian.Uint16(pkt[1:3])) * 100
	channels = int(pkt[3] & 0x0F)
	if channels != 1 && channels != 2 {
		return nil, 0, 0, 0, false
	}
	frames = int(binary.BigEndian.Uint16(pkt[4:6]))
	hdrSize := 6 + channels*3
	if frames <= 0 || len(pkt) < hdrSize {
		return nil, 0, 0, 0, false
	}

	samples = make([]int16, frames*channels)
	var pred [2]int
	var idx [2]int
	for c := 0; c < channels; c++ {
		off := 6 + c*3
		pred[c] = int(int16(binary.LittleEndian.Uint16(pkt[off : off+2])))
		idx[c] = clampInt(int(pkt[off+2]), 0, 88)
		samples[c] = int16(pred[c])
	}

	inPos := hdrSize
	lowHalf := true
	for f := 1; f < frames; f++ {
		base := f * channels
		for c := 0; c < channels; c++ {
			if inPos >= len(pkt) {
				break
			}
			var code int
			if lowHalf {
				code = int(pkt[inPos] & 0x0F)
				lowHalf = false
			} else {
				code = int((pkt[inPos] >> 4) & 0x0F)
				inPos++
				lowHalf = true
			}
			step := imaStepTable[idx[c]]
			vpdiff := step >> 3
			if (code & 4) != 0 {
				vpdiff += step
			}
			if (code & 2) != 0 {
				vpdiff += step >> 1
			}
			if (code & 1) != 0 {
				vpdiff += step >> 2
			}
			if (code & 8) != 0 {
				pred[c] = clampInt(pred[c]-vpdiff, -32768, 32767)
			} else {
				pred[c] = clampInt(pred[c]+vpdiff, -32768, 32767)
			}
			idx[c] = clampInt(idx[c]+imaIndexTable[code], 0, 88)
			samples[base+c] = int16(pred[c])
		}
	}
	return samples, frames, channels, sampleRate, true
}
