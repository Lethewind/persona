package openaispeech

import (
	"bytes"
	"encoding/binary"
)

const (
	sampleRate        = 16000
	bytesPerSec       = sampleRate * 2 // mono PCM16LE at 16 kHz
	maxWAVHeaderBytes = 64 << 10       // cap buffered RIFF/WAVE header bytes while streaming
)

const (
	wavHeaderNotWAV = iota
	wavHeaderNeedMore
	wavHeaderReady
	wavHeaderUnsupported
)

const (
	wavFormatPCM        = 1
	wavFormatExtensible = 0xFFFE
)

// ksDataFormatSubtypePCM is the KSDATAFORMAT_SUBTYPE_PCM GUID
// (00000001-0000-0010-8000-00aa00389b71) used by WAVE_FORMAT_EXTENSIBLE.
var ksDataFormatSubtypePCM = [16]byte{
	0x01, 0x00, 0x00, 0x00,
	0x00, 0x00,
	0x10, 0x00,
	0x80, 0x00,
	0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
}

func samplesToSec(n int64) float64 { return float64(n) / sampleRate }

func secToSamples(s float64) int64 { return int64(s * sampleRate) }

// encodeWAV wraps mono 16 kHz PCM16LE bytes in a standard 44-byte RIFF/WAVE header.
func encodeWAV(pcm []byte) []byte {
	n := len(pcm) &^ 1
	out := make([]byte, 44+n)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(36+n))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(out[20:22], 1)  // AudioFormat = PCM
	binary.LittleEndian.PutUint16(out[22:24], 1)  // NumChannels = mono
	binary.LittleEndian.PutUint32(out[24:28], sampleRate)
	binary.LittleEndian.PutUint32(out[28:32], bytesPerSec)
	binary.LittleEndian.PutUint16(out[32:34], 2)  // BlockAlign
	binary.LittleEndian.PutUint16(out[34:36], 16) // BitsPerSample
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(n))
	copy(out[44:], pcm[:n])
	return out
}

// inspectWAVHeader examines the prefix of a stream to determine whether it is a
// valid mono 16-bit PCM RIFF/WAVE header, an unsupported WAV format, still needs
// more bytes to reach the "data" chunk, or is not WAV.
func inspectWAVHeader(buf []byte) (dataOffset int, rate int, status int) {
	if len(buf) < 4 {
		if string(buf) != "RIFF"[:len(buf)] {
			return 0, 0, wavHeaderNotWAV
		}
		return 0, 0, wavHeaderNeedMore
	}
	if string(buf[0:4]) != "RIFF" {
		return 0, 0, wavHeaderNotWAV
	}
	if len(buf) < 12 {
		if len(buf) > 8 && string(buf[8:]) != "WAVE"[:len(buf)-8] {
			return 0, 0, wavHeaderNotWAV
		}
		return 0, 0, wavHeaderNeedMore
	}
	if string(buf[8:12]) != "WAVE" {
		return 0, 0, wavHeaderNotWAV
	}

	sawFmt := false
	pos := 12
	for {
		if pos+8 > maxWAVHeaderBytes {
			return 0, 0, wavHeaderNotWAV
		}
		if pos+8 > len(buf) {
			return 0, 0, wavHeaderNeedMore
		}
		id := string(buf[pos : pos+4])
		size := uint64(binary.LittleEndian.Uint32(buf[pos+4 : pos+8]))
		pos += 8
		if id == "data" {
			if !sawFmt {
				return 0, 0, wavHeaderUnsupported
			}
			return pos, rate, wavHeaderReady
		}
		if id == "fmt " {
			if size < 16 {
				return 0, 0, wavHeaderUnsupported
			}
			if pos+16 > maxWAVHeaderBytes {
				return 0, 0, wavHeaderNotWAV
			}
			if pos+16 > len(buf) {
				return 0, 0, wavHeaderNeedMore
			}
			audioFormat := binary.LittleEndian.Uint16(buf[pos : pos+2])
			channels := binary.LittleEndian.Uint16(buf[pos+2 : pos+4])
			wavRate := int(binary.LittleEndian.Uint32(buf[pos+4 : pos+8]))
			bitsPerSample := binary.LittleEndian.Uint16(buf[pos+14 : pos+16])
			if channels != 1 || bitsPerSample != 16 {
				return 0, 0, wavHeaderUnsupported
			}
			switch audioFormat {
			case wavFormatPCM:
			case wavFormatExtensible:
				if size < 40 {
					return 0, 0, wavHeaderUnsupported
				}
				if pos+40 > maxWAVHeaderBytes {
					return 0, 0, wavHeaderNotWAV
				}
				if pos+40 > len(buf) {
					return 0, 0, wavHeaderNeedMore
				}
				cbSize := binary.LittleEndian.Uint16(buf[pos+16 : pos+18])
				validBits := binary.LittleEndian.Uint16(buf[pos+18 : pos+20])
				if cbSize < 22 || (validBits != 0 && validBits != 16) || !bytes.Equal(buf[pos+24:pos+40], ksDataFormatSubtypePCM[:]) {
					return 0, 0, wavHeaderUnsupported
				}
			default:
				return 0, 0, wavHeaderUnsupported
			}
			rate = wavRate
			sawFmt = true
		}
		step := size + (size & 1) // RIFF chunks are word-aligned
		if step > uint64(maxWAVHeaderBytes-pos) {
			return 0, 0, wavHeaderNotWAV
		}
		if step > uint64(len(buf)-pos) {
			return 0, 0, wavHeaderNeedMore
		}
		pos += int(step)
	}
}

// parseWAVHeader checks whether buf starts with a complete RIFF/WAVE header and
// returns the offset of the raw PCM payload inside the "data" chunk and the sample rate.
func parseWAVHeader(buf []byte) (dataOffset int, rate int, ok bool) {
	off, r, status := inspectWAVHeader(buf)
	return off, r, status == wavHeaderReady
}
