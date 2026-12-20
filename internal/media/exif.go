package media

import (
	"encoding/binary"
	"math"
	"time"
)

// exifInfo is what is read from an EXIF block before it is dropped.
type exifInfo struct {
	orientation int        // 1 to 8; 1 when absent or invalid
	takenAt     *time.Time // the wall-clock time, written as if it were UTC
	offsetMin   *int       // minutes east of UTC, when the camera recorded it
	lat, lon    *float64
}

// A small, strict TIFF reader: every offset is checked, nothing is followed
// twice, and anything odd is skipped. It never panics.
type tiff struct {
	b  []byte
	bo binary.ByteOrder
}

type ifdEntry struct {
	typ   uint16
	count uint32
	val   []byte // the value bytes, wherever they live
}

func parseExif(b []byte) exifInfo {
	info := exifInfo{orientation: 1}
	t, ok := newTIFF(b)
	if !ok {
		return info
	}
	ifd0 := t.ifd(t.u32(4))
	if e, ok := ifd0[0x0112]; ok && e.typ == 3 && e.count == 1 {
		if o := int(t.bo.Uint16(e.val)); o >= 1 && o <= 8 {
			info.orientation = o
		}
	}
	exif := map[uint16]ifdEntry{}
	if e, ok := ifd0[0x8769]; ok && e.typ == 4 && e.count == 1 {
		exif = t.ifd(t.bo.Uint32(e.val))
	}
	// The best date first: when the shutter was pressed, then when it was digitised, then the file's date.
	for _, c := range [][3]uint16{{0x9003, 0x9011}, {0x9004, 0x9012}} {
		if info.takenAt = t.date(exif, c[0]); info.takenAt != nil {
			info.offsetMin = t.offset(exif, c[1])
			break
		}
	}
	if info.takenAt == nil {
		if info.takenAt = t.date(ifd0, 0x0132); info.takenAt != nil {
			info.offsetMin = t.offset(exif, 0x9010)
		}
	}
	if e, ok := ifd0[0x8825]; ok && e.typ == 4 && e.count == 1 {
		info.lat, info.lon = t.gps(t.ifd(t.bo.Uint32(e.val)))
	}
	return info
}

func newTIFF(b []byte) (*tiff, bool) {
	if len(b) < 8 {
		return nil, false
	}
	t := &tiff{b: b}
	switch string(b[:4]) {
	case "II*\x00":
		t.bo = binary.LittleEndian
	case "MM\x00*":
		t.bo = binary.BigEndian
	default:
		return nil, false
	}
	return t, true
}

func (t *tiff) u32(off int) uint32 {
	if off < 0 || off+4 > len(t.b) {
		return 0
	}
	return t.bo.Uint32(t.b[off:])
}

var typeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 10: 8}

// ifd reads one directory. Entries with an unknown type or a value outside the
// block are left out.
func (t *tiff) ifd(off uint32) map[uint16]ifdEntry {
	m := map[uint16]ifdEntry{}
	o := int(off)
	if off == 0 || o < 8 || o+2 > len(t.b) {
		return m
	}
	n := int(t.bo.Uint16(t.b[o:]))
	for i := 0; i < n; i++ {
		p := o + 2 + 12*i
		if p+12 > len(t.b) {
			break
		}
		tag, typ, count := t.bo.Uint16(t.b[p:]), t.bo.Uint16(t.b[p+2:]), t.bo.Uint32(t.b[p+4:])
		sz, ok := typeSize[typ]
		if !ok || count == 0 || uint64(count)*uint64(sz) > uint64(len(t.b)) {
			continue
		}
		size := int(count) * sz
		val := t.b[p+8 : p+12]
		if size > 4 {
			vo := int(t.bo.Uint32(val))
			if vo < 8 || vo+size > len(t.b) {
				continue
			}
			val = t.b[vo : vo+size]
		} else {
			val = val[:size]
		}
		m[tag] = ifdEntry{typ, count, val}
	}
	return m
}

func ascii(m map[uint16]ifdEntry, tag uint16) (string, bool) {
	e, ok := m[tag]
	if !ok || e.typ != 2 {
		return "", false
	}
	s := e.val
	for i, c := range s {
		if c == 0 {
			s = s[:i]
			break
		}
	}
	return string(s), len(s) > 0 && len(s) <= 32
}

// date reads "2006:01:02 15:04:05". Dates that are not real (all zeros, the
// year 1 or 9999) are ignored.
func (t *tiff) date(m map[uint16]ifdEntry, tag uint16) *time.Time {
	s, ok := ascii(m, tag)
	if !ok {
		return nil
	}
	d, err := time.Parse("2006:01:02 15:04:05", s)
	if err != nil || d.Year() < 1900 || d.Year() > 2200 {
		return nil
	}
	return &d
}

// offset reads "+05:30" as minutes east of UTC.
func (t *tiff) offset(m map[uint16]ifdEntry, tag uint16) *int {
	s, ok := ascii(m, tag)
	if !ok || len(s) != 6 || s[3] != ':' || (s[0] != '+' && s[0] != '-') {
		return nil
	}
	var h, mi int
	for _, p := range [][2]any{{&h, s[1:3]}, {&mi, s[4:6]}} {
		for _, c := range p[1].(string) {
			if c < '0' || c > '9' {
				return nil
			}
			*p[0].(*int) = *p[0].(*int)*10 + int(c-'0')
		}
	}
	v := h*60 + mi
	if h > 14 || mi > 59 || v > 14*60 {
		return nil
	}
	if s[0] == '-' {
		v = -v
	}
	return &v
}

func (t *tiff) degrees(m map[uint16]ifdEntry, tag uint16) (float64, bool) {
	e, ok := m[tag]
	if !ok || e.typ != 5 || e.count != 3 {
		return 0, false
	}
	var v [3]float64
	for i := range v {
		num, den := t.bo.Uint32(e.val[8*i:]), t.bo.Uint32(e.val[8*i+4:])
		if den == 0 {
			return 0, false
		}
		v[i] = float64(num) / float64(den)
	}
	if v[1] >= 60 || v[2] > 60 {
		return 0, false
	}
	return v[0] + v[1]/60 + v[2]/3600, true
}

func (t *tiff) gps(m map[uint16]ifdEntry) (lat, lon *float64) {
	latV, ok1 := t.degrees(m, 2)
	lonV, ok2 := t.degrees(m, 4)
	latRef, ok3 := ascii(m, 1)
	lonRef, ok4 := ascii(m, 3)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return nil, nil
	}
	switch latRef {
	case "N":
	case "S":
		latV = -latV
	default:
		return nil, nil
	}
	switch lonRef {
	case "E":
	case "W":
		lonV = -lonV
	default:
		return nil, nil
	}
	// Zero and zero is what cameras write when they have no fix.
	if math.Abs(latV) > 90 || math.Abs(lonV) > 180 || (latV == 0 && lonV == 0) {
		return nil, nil
	}
	return &latV, &lonV
}

// orientationTIFF is a complete EXIF block holding only the orientation. It is
// 26 bytes, so a photo keeps its rotation and nothing else.
func orientationTIFF(o int) []byte {
	return []byte{
		'I', 'I', 42, 0, 8, 0, 0, 0, // header; the first directory follows at 8
		1, 0, // one entry
		0x12, 0x01, 3, 0, 1, 0, 0, 0, byte(o), 0, 0, 0, // Orientation, SHORT
		0, 0, 0, 0, // no next directory
	}
}
