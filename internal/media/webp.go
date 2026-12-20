package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// cleanWebP rewrites the RIFF container with the image data and the colour
// profile, and drops EXIF, XMP, unknown chunks and anything after the end of
// the RIFF data. EXIF is read first. The VP8X header is made again from what
// is kept, so its flags always match the file. Animation is refused.
func cleanWebP(b []byte) (*cleaned, error) {
	c := &cleaned{orientation: 1}
	riff := int(binary.LittleEndian.Uint32(b[4:]))
	if riff < 4 || 8+riff > len(b) || riff > 1<<31 {
		return nil, fmt.Errorf("%w: WebP is cut short", ErrCorrupt)
	}
	end := 8 + riff
	c.trailing = len(b) - end

	var (
		hasVP8X, alpha, lossless bool
		canvasW, canvasH         int
		icc, alph, image         []byte
		sawExif                  bool
	)
	for pos := 12; pos < end; {
		if pos+8 > end {
			return nil, fmt.Errorf("%w: WebP is cut short", ErrCorrupt)
		}
		start, tag, n := pos, string(b[pos:pos+4]), int(binary.LittleEndian.Uint32(b[pos+4:]))
		if n < 0 || pos+8+n > end {
			return nil, fmt.Errorf("%w: WebP is cut short", ErrCorrupt)
		}
		data := b[pos+8 : pos+8+n]
		pos += 8 + n + n&1
		switch tag {
		case "VP8X":
			if start != 12 || n != 10 {
				return nil, fmt.Errorf("%w: WebP header", ErrCorrupt)
			}
			if data[0]&0x02 != 0 {
				return nil, ErrAnimated
			}
			hasVP8X, alpha = true, data[0]&0x10 != 0
			canvasW = 1 + (int(data[4]) | int(data[5])<<8 | int(data[6])<<16)
			canvasH = 1 + (int(data[7]) | int(data[8])<<8 | int(data[9])<<16)
		case "ICCP":
			icc = data
		case "ALPH":
			alph = data
		case "VP8 ", "VP8L":
			if image != nil {
				return nil, fmt.Errorf("%w: WebP has two images", ErrCorrupt)
			}
			var a bool
			var err error
			lossless = tag == "VP8L"
			if c.w, c.h, a, err = webpSize(data, lossless); err != nil {
				return nil, err
			}
			alpha = alpha || a
			image = appendWebPChunk(nil, tag, data)
			per := int64(5) // planes and an alpha plane
			if lossless {
				per = 6
			}
			c.decodeBytes = int64(c.w)*int64(c.h)*per + 8<<20
		case "EXIF":
			if !sawExif {
				sawExif = true
				info := parseExif(bytes.TrimPrefix(data, []byte("Exif\x00\x00")))
				c.meta, c.orientation = info, info.orientation
			}
		case "ANIM", "ANMF":
			return nil, ErrAnimated
		}
	}
	if image == nil {
		return nil, fmt.Errorf("%w: WebP has no image", ErrCorrupt)
	}
	if hasVP8X && (canvasW != c.w || canvasH != c.h) {
		return nil, fmt.Errorf("%w: WebP size", ErrCorrupt)
	}
	if alph != nil && lossless {
		return nil, fmt.Errorf("%w: WebP alpha", ErrCorrupt)
	}
	c.meta.orientation = c.orientation
	c.icc = icc
	if len(c.icc) > maxICC {
		c.icc = nil
	}

	var body []byte
	if hasVP8X || c.orientation != 1 {
		flags := byte(0)
		if len(icc) > 0 {
			flags |= 0x20
		}
		if alpha || alph != nil {
			flags |= 0x10
		}
		if c.orientation != 1 {
			flags |= 0x08
		}
		x := []byte{flags, 0, 0, 0, byte(c.w - 1), byte((c.w - 1) >> 8), byte((c.w - 1) >> 16), byte(c.h - 1), byte((c.h - 1) >> 8), byte((c.h - 1) >> 16)}
		body = appendWebPChunk(body, "VP8X", x)
		if len(icc) > 0 {
			body = appendWebPChunk(body, "ICCP", icc)
		}
		if alph != nil {
			body = appendWebPChunk(body, "ALPH", alph)
		}
	}
	body = append(body, image...)
	if c.orientation != 1 {
		body = appendWebPChunk(body, "EXIF", orientationTIFF(c.orientation))
	}
	out := make([]byte, 0, 12+len(body))
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(4+len(body)))
	out = append(out, "WEBP"...)
	c.data = append(out, body...)
	return c, nil
}

func appendWebPChunk(out []byte, tag string, data []byte) []byte {
	out = append(out, tag...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	out = append(out, data...)
	if len(data)&1 == 1 {
		out = append(out, 0)
	}
	return out
}

// webpSize reads the size, and for lossless images whether alpha is used, from
// the start of the VP8 or VP8L bitstream.
func webpSize(d []byte, lossless bool) (w, h int, alpha bool, err error) {
	if lossless {
		if len(d) < 5 || d[0] != 0x2f {
			return 0, 0, false, fmt.Errorf("%w: WebP lossless header", ErrCorrupt)
		}
		bits := binary.LittleEndian.Uint32(d[1:])
		if bits>>29 != 0 {
			return 0, 0, false, fmt.Errorf("%w: WebP version", ErrUnsupported)
		}
		return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1, bits>>28&1 == 1, nil
	}
	if len(d) < 10 || d[0]&1 != 0 || d[3] != 0x9d || d[4] != 0x01 || d[5] != 0x2a {
		return 0, 0, false, fmt.Errorf("%w: WebP lossy header", ErrCorrupt)
	}
	return int(binary.LittleEndian.Uint16(d[6:]) & 0x3fff), int(binary.LittleEndian.Uint16(d[8:]) & 0x3fff), false, nil
}
