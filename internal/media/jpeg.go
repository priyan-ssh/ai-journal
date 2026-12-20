package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// cleanJPEG copies the image segments of a JPEG and nothing else. It is a
// whitelist: tables, frame and scan headers, entropy-coded data, the colour
// profile and the Adobe colour flag are kept byte for byte; JFIF is rewritten
// without its thumbnail; EXIF is read and replaced by one holding only the
// orientation; every other segment, and anything after the end of the image
// (motion-photo video, extra JPEGs listed by MPF), is dropped. Structure it
// does not understand is refused.
func cleanJPEG(b []byte) (*cleaned, error) {
	var (
		c        = &cleaned{orientation: 1}
		jfif     []byte
		kept     [][]byte
		iccParts = map[int][]byte{}
		iccCount int
		sawExif  bool
		sawSOF   bool
		scans    int
		i        = 2 // after SOI
	)
	for {
		for i+1 < len(b) && b[i] == 0xFF && b[i+1] == 0xFF { // fill bytes before a marker
			i++
		}
		if i+2 > len(b) || b[i] != 0xFF {
			return nil, fmt.Errorf("%w: JPEG structure", ErrCorrupt)
		}
		m := b[i+1]
		i += 2
		if m == 0xD9 { // EOI
			if scans == 0 {
				return nil, fmt.Errorf("%w: JPEG has no image data", ErrCorrupt)
			}
			c.trailing = len(b) - i
			break
		}
		if m == 0xD8 || (m >= 0xD0 && m <= 0xD7) || m == 0x01 || m == 0x00 {
			return nil, fmt.Errorf("%w: JPEG structure", ErrCorrupt)
		}
		if i+2 > len(b) {
			return nil, fmt.Errorf("%w: JPEG is cut short", ErrCorrupt)
		}
		n := int(binary.BigEndian.Uint16(b[i:]))
		if n < 2 || i+n > len(b) {
			return nil, fmt.Errorf("%w: JPEG is cut short", ErrCorrupt)
		}
		seg, payload := b[i-2:i+n], b[i+2:i+n]
		i += n

		switch {
		case m == 0xC0 || m == 0xC1 || m == 0xC2:
			if sawSOF {
				return nil, fmt.Errorf("%w: JPEG has two frames", ErrCorrupt)
			}
			if err := c.frame(payload, m == 0xC2); err != nil {
				return nil, err
			}
			sawSOF = true
			kept = append(kept, seg)
		case m == 0xC4 || m == 0xDB || m == 0xDD: // DHT, DQT, DRI
			kept = append(kept, seg)
		case m == 0xDA: // SOS: the header, then the entropy-coded data up to the next marker
			if !sawSOF {
				return nil, fmt.Errorf("%w: JPEG scan before frame", ErrCorrupt)
			}
			j := i
			for j < len(b) {
				if b[j] != 0xFF {
					j++
					continue
				}
				k := j + 1
				for k < len(b) && b[k] == 0xFF {
					k++
				}
				if k >= len(b) {
					return nil, fmt.Errorf("%w: JPEG is cut short", ErrCorrupt)
				}
				if b[k] == 0x00 || (b[k] >= 0xD0 && b[k] <= 0xD7) { // stuffed byte or restart marker
					j = k + 1
					continue
				}
				break
			}
			if j >= len(b) {
				return nil, fmt.Errorf("%w: JPEG is cut short", ErrCorrupt)
			}
			kept = append(kept, b[i-n-2:j]) // header and data as one piece
			i = j
			scans++
		case m == 0xE0:
			if jfif == nil && len(payload) >= 14 && string(payload[:5]) == "JFIF\x00" {
				// version, units and density only; a thumbnail is dropped.
				jfif = append([]byte{0xFF, 0xE0, 0, 16}, payload[:12]...)
				jfif = append(jfif, 0, 0)
			}
		case m == 0xE1:
			if !sawExif && bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
				sawExif = true
				info := parseExif(payload[6:])
				c.meta, c.orientation = info, info.orientation
			}
		case m == 0xE2:
			if len(payload) > 14 && string(payload[:12]) == "ICC_PROFILE\x00" {
				kept = append(kept, seg)
				seq, count := int(payload[12]), int(payload[13])
				if iccCount == 0 {
					iccCount = count
				}
				if count == iccCount && seq >= 1 && seq <= count && iccParts[seq] == nil {
					iccParts[seq] = payload[14:]
				}
			}
		case m == 0xEE:
			if len(payload) == 12 && string(payload[:5]) == "Adobe" {
				kept = append(kept, seg)
			}
		case (m >= 0xE3 && m <= 0xEF) || m == 0xFE: // other APPn and comments
		default: // arithmetic coding, lossless, hierarchical, DNL and the reserved markers
			return nil, fmt.Errorf("%w: JPEG kind", ErrUnsupported)
		}
	}
	if !sawSOF {
		return nil, fmt.Errorf("%w: JPEG has no frame", ErrCorrupt)
	}
	c.meta.orientation = c.orientation

	out := make([]byte, 0, len(b))
	out = append(out, 0xFF, 0xD8)
	out = append(out, jfif...)
	if c.orientation != 1 {
		t := orientationTIFF(c.orientation)
		out = append(out, 0xFF, 0xE1, 0, byte(2+6+len(t)))
		out = append(out, "Exif\x00\x00"...)
		out = append(out, t...)
	}
	for _, s := range kept {
		out = append(out, s...)
	}
	out = append(out, 0xFF, 0xD9)
	c.data = out

	if iccCount > 0 && len(iccParts) == iccCount {
		for s := 1; s <= iccCount; s++ {
			c.icc = append(c.icc, iccParts[s]...)
		}
		if len(c.icc) > maxICC {
			c.icc = nil
		}
	}
	return c, nil
}

const maxICC = 4 << 20

// frame reads a start-of-frame header: size, components and sampling.
func (c *cleaned) frame(p []byte, progressive bool) error {
	if len(p) < 6 || p[0] != 8 {
		return fmt.Errorf("%w: only 8-bit JPEG is supported", ErrUnsupported)
	}
	c.h, c.w = int(binary.BigEndian.Uint16(p[1:])), int(binary.BigEndian.Uint16(p[3:]))
	n := int(p[5])
	if c.h == 0 || c.w == 0 {
		return fmt.Errorf("%w: JPEG size", ErrCorrupt)
	}
	if (n != 1 && n != 3 && n != 4) || len(p) != 6+3*n {
		return fmt.Errorf("%w: JPEG components", ErrUnsupported)
	}
	hmax, vmax, sum := 1, 1, 0
	for k := 0; k < n; k++ {
		h, v := int(p[7+3*k]>>4), int(p[7+3*k]&15)
		if h < 1 || h > 4 || v < 1 || v > 4 {
			return fmt.Errorf("%w: JPEG sampling", ErrCorrupt)
		}
		hmax, vmax = max(hmax, h), max(vmax, v)
		sum += h * v
	}
	// Planes take samples per pixel in bytes; a progressive JPEG also keeps
	// four bytes per sample until the last scan; a four-component image (CMYK)
	// is converted to four bytes per pixel. Colour photos are scaled from
	// their planes, so they need nothing more.
	px := int64(c.w) * int64(c.h)
	per := float64(sum) / float64(hmax*vmax)
	if progressive {
		per *= 5
	}
	if n >= 4 {
		per += 4
	}
	c.decodeBytes = int64(float64(px)*per*1.1) + 8<<20
	return nil
}
