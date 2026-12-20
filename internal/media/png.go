package media

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
)

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// cleanPNG copies the chunks that decoding and colour need (header, palette,
// transparency, colour and gamma information, pixel data) and drops text,
// time, physical size and unknown ancillary chunks, and anything after IEND.
// The eXIf chunk is read and replaced by one holding only the orientation.
// Every chunk's CRC is checked. Unknown critical chunks and animation are refused.
func cleanPNG(b []byte) (*cleaned, error) {
	c := &cleaned{orientation: 1}
	var (
		kept       [][]byte // chunks after IHDR, in order, with their length and CRC
		ihdr       []byte
		sawExif    bool
		sawIDAT    bool
		endIDAT    bool
		sawEnd     bool
		iccProfile []byte
		pos        = len(pngSig)
	)
	for !sawEnd {
		if pos+12 > len(b) {
			return nil, fmt.Errorf("%w: PNG is cut short", ErrCorrupt)
		}
		n := binary.BigEndian.Uint32(b[pos:])
		if n > 0x7fffffff || uint64(pos)+12+uint64(n) > uint64(len(b)) {
			return nil, fmt.Errorf("%w: PNG is cut short", ErrCorrupt)
		}
		end := pos + 12 + int(n)
		name, data := string(b[pos+4:pos+8]), b[pos+8:pos+8+int(n)]
		if crc32.ChecksumIEEE(b[pos+4:pos+8+int(n)]) != binary.BigEndian.Uint32(b[end-4:]) {
			return nil, fmt.Errorf("%w: PNG checksum", ErrCorrupt)
		}
		chunk := b[pos:end]
		pos = end
		if ihdr == nil && name != "IHDR" {
			return nil, fmt.Errorf("%w: PNG has no header", ErrCorrupt)
		}
		if name != "IDAT" && sawIDAT {
			endIDAT = true
		}
		switch name {
		case "IHDR":
			if ihdr != nil || len(data) != 13 {
				return nil, fmt.Errorf("%w: PNG header", ErrCorrupt)
			}
			if data[10] != 0 || data[11] != 0 || data[12] > 1 {
				return nil, fmt.Errorf("%w: PNG method", ErrUnsupported)
			}
			ihdr = chunk
			w, h := binary.BigEndian.Uint32(data), binary.BigEndian.Uint32(data[4:])
			if w == 0 || h == 0 {
				return nil, fmt.Errorf("%w: PNG size", ErrCorrupt)
			}
			if w > MaxSide || h > MaxSide {
				return nil, fmt.Errorf("%w: PNG size", ErrTooBig)
			}
			c.w, c.h = int(w), int(h)
			c.decodeBytes = pngDecodeBytes(c.w, c.h, data[8], data[9], data[12] == 1)
			if c.decodeBytes == 0 {
				return nil, fmt.Errorf("%w: PNG colour type", ErrCorrupt)
			}
		case "IDAT":
			if endIDAT {
				return nil, fmt.Errorf("%w: PNG pixel data is split", ErrCorrupt)
			}
			if !sawIDAT {
				sawIDAT = true
				kept = append(kept, nil) // the eXIf chunk goes here
			}
			kept = append(kept, chunk)
		case "IEND":
			if len(data) != 0 || !sawIDAT {
				return nil, fmt.Errorf("%w: PNG end", ErrCorrupt)
			}
			sawEnd = true
		case "PLTE", "tRNS", "gAMA", "cHRM", "sRGB", "sBIT", "cICP":
			kept = append(kept, chunk)
		case "iCCP":
			kept = append(kept, chunk)
			if iccProfile == nil {
				iccProfile = pngProfile(data)
			}
		case "eXIf":
			if !sawExif {
				sawExif = true
				info := parseExif(data)
				c.meta, c.orientation = info, info.orientation
			}
		case "acTL", "fcTL", "fdAT":
			return nil, ErrAnimated
		default:
			// Text, time, physical size, histograms and the like are dropped; a
			// chunk this reader does not know, and that decoding may need, is not.
			if name[0] >= 'A' && name[0] <= 'Z' {
				return nil, fmt.Errorf("%w: PNG chunk", ErrUnsupported)
			}
		}
	}
	c.trailing = len(b) - pos
	c.meta.orientation = c.orientation
	c.icc = iccProfile

	out := make([]byte, 0, len(b))
	out = append(out, pngSig...)
	out = append(out, ihdr...)
	for _, k := range kept {
		if k == nil {
			if c.orientation != 1 {
				out = appendChunk(out, "eXIf", orientationTIFF(c.orientation))
			}
			continue
		}
		out = append(out, k...)
	}
	out = appendChunk(out, "IEND", nil)
	c.data = out
	return c, nil
}

func appendChunk(out []byte, name string, data []byte) []byte {
	out = binary.BigEndian.AppendUint32(out, uint32(len(data)))
	start := len(out)
	out = append(out, name...)
	out = append(out, data...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[start:]))
}

// pngDecodeBytes is an upper bound of what Go's decoder allocates; 0 for a
// combination of colour type and depth that PNG does not allow.
func pngDecodeBytes(w, h int, depth, colour byte, interlaced bool) int64 {
	var per int64
	switch colour {
	case 0: // grey
		if depth != 1 && depth != 2 && depth != 4 && depth != 8 && depth != 16 {
			return 0
		}
		per = 1 + int64(depth/16)
	case 2, 4, 6: // colour, grey with alpha, colour with alpha
		if depth != 8 && depth != 16 {
			return 0
		}
		per = 4 * int64(depth/8)
	case 3:
		if depth != 1 && depth != 2 && depth != 4 && depth != 8 {
			return 0
		}
		per = 1
	default:
		return 0
	}
	if interlaced {
		per *= 2
	}
	return int64(w)*int64(h)*per + 8<<20
}

// pngProfile inflates the profile of an iCCP chunk, which is a name, a method
// byte and a zlib stream, within a limit.
func pngProfile(data []byte) []byte {
	i := bytes.IndexByte(data, 0)
	if i < 1 || i > 80 || i+2 > len(data) || data[i+1] != 0 {
		return nil
	}
	z, err := zlib.NewReader(bytes.NewReader(data[i+2:]))
	if err != nil {
		return nil
	}
	p, err := io.ReadAll(io.LimitReader(z, maxICC+1))
	if err != nil || len(p) > maxICC {
		return nil
	}
	return p
}
