package media

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"testing"
)

// Strings that must never survive cleaning.
const (
	secretMake    = "SECRETCAMERA"
	secretNote    = "PRIVATEMAKERNOTE"
	secretXMP     = "PRIVATEXMPGPS"
	secretIPTC    = "PRIVATEIPTC"
	secretComment = "PRIVATECOMMENT"
	secretText    = "PRIVATEPNGTEXT"
	secretClip    = "PRIVATEMOTIONCLIP"
)

var secrets = []string{secretMake, secretNote, secretXMP, secretIPTC, secretComment, secretText, secretClip, "GPSLatitude"}

// ---- EXIF builder ----

type ent struct {
	tag, typ uint16
	count    uint32
	val      []byte
	ptr      int // index of the ifd this entry points to, when typ is 4 and ptr > 0
}

type ifd struct{ ents []ent }

func (i *ifd) size() int { return 2 + 12*len(i.ents) + 4 }

func assemble(ifds []*ifd) []byte {
	out := []byte{'I', 'I', 42, 0, 8, 0, 0, 0}
	offs := make([]int, len(ifds))
	off := 8
	for k, i := range ifds {
		offs[k] = off
		off += i.size()
	}
	data := []byte{}
	body := []byte{}
	for _, i := range ifds {
		body = binary.LittleEndian.AppendUint16(body, uint16(len(i.ents)))
		for _, e := range i.ents {
			body = binary.LittleEndian.AppendUint16(body, e.tag)
			body = binary.LittleEndian.AppendUint16(body, e.typ)
			body = binary.LittleEndian.AppendUint32(body, e.count)
			switch {
			case e.ptr > 0:
				body = binary.LittleEndian.AppendUint32(body, uint32(offs[e.ptr]))
			case len(e.val) <= 4:
				v := append([]byte{}, e.val...)
				for len(v) < 4 {
					v = append(v, 0)
				}
				body = append(body, v...)
			default:
				body = binary.LittleEndian.AppendUint32(body, uint32(off+len(data)))
				data = append(data, e.val...)
				if len(data)%2 == 1 {
					data = append(data, 0)
				}
			}
		}
		body = append(body, 0, 0, 0, 0)
	}
	return append(append(out, body...), data...)
}

func short(v int) []byte { return binary.LittleEndian.AppendUint16(nil, uint16(v)) }

func rationals(vals ...[2]uint32) []byte {
	var b []byte
	for _, v := range vals {
		b = binary.LittleEndian.AppendUint32(b, v[0])
		b = binary.LittleEndian.AppendUint32(b, v[1])
	}
	return b
}

func dms(deg float64) []byte {
	d := math.Floor(deg)
	m := math.Floor((deg - d) * 60)
	s := ((deg-d)*60 - m) * 60
	return rationals([2]uint32{uint32(d), 1}, [2]uint32{uint32(m), 1}, [2]uint32{uint32(math.Round(s * 1000)), 1000})
}

type exifSpec struct {
	orientation int
	date        string // "2024:07:14 18:30:05"
	offset      string // "+05:30"
	lat, lon    float64
	gps         bool
}

func buildExif(s exifSpec) []byte {
	asc := func(t string) []byte { return append([]byte(t), 0) }
	ifd0 := &ifd{ents: []ent{
		{tag: 0x010f, typ: 2, count: uint32(len(secretMake) + 1), val: asc(secretMake)},
		{tag: 0x0112, typ: 3, count: 1, val: short(s.orientation)},
		{tag: 0x0132, typ: 2, count: 20, val: asc("2020:01:01 00:00:00")},
		{tag: 0x8769, typ: 4, count: 1, ptr: 1},
	}}
	exif := &ifd{ents: []ent{
		{tag: 0x9003, typ: 2, count: 20, val: asc(s.date)},
		{tag: 0x927c, typ: 7, count: uint32(len(secretNote)), val: []byte(secretNote)},
	}}
	if s.offset != "" {
		exif.ents = append(exif.ents, ent{tag: 0x9011, typ: 2, count: 7, val: asc(s.offset)})
	}
	ifds := []*ifd{ifd0, exif}
	if s.gps {
		ref := func(neg bool, p, n string) []byte {
			if neg {
				return asc(n)
			}
			return asc(p)
		}
		ifd0.ents = append(ifd0.ents, ent{tag: 0x8825, typ: 4, count: 1, ptr: 2})
		ifds = append(ifds, &ifd{ents: []ent{
			{tag: 1, typ: 2, count: 2, val: ref(s.lat < 0, "N", "S")},
			{tag: 2, typ: 5, count: 3, val: dms(math.Abs(s.lat))},
			{tag: 3, typ: 2, count: 2, val: ref(s.lon < 0, "E", "W")},
			{tag: 4, typ: 5, count: 3, val: dms(math.Abs(s.lon))},
		}})
	}
	return assemble(ifds)
}

// ---- picture ----

// scene is an asymmetric picture, so that a wrong rotation shows.
func scene(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{uint8(255 * x / w), uint8(255 * y / h), 90, 255}
			if x < w/4 && y < h/4 { // the top-left corner is red
				c = color.RGBA{255, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	return img
}

// ---- JPEG ----

type jpegSpec struct {
	exif    *exifSpec
	motion  bool // an MP4 after the image, and a second JPEG, like a motion photo and MPF
	profile []byte
	adobe   bool
	extra   [][]byte // segments (marker included) inserted after SOI
}

func seg(marker byte, payload []byte) []byte {
	b := []byte{0xFF, marker, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}
	return append(b, payload...)
}

func makeJPEG(t testing.TB, w, h int, s jpegSpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, scene(w, h), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	enc := buf.Bytes()
	var ins []byte
	// JFIF with a 2x1 thumbnail that contains private pixels.
	ins = append(ins, seg(0xE0, append([]byte("JFIF\x00\x01\x02\x01\x00\x48\x00\x48\x02\x01"), 1, 2, 3, 4, 5, 6))...)
	if s.exif != nil {
		ins = append(ins, seg(0xE1, append([]byte("Exif\x00\x00"), buildExif(*s.exif)...))...)
	}
	ins = append(ins, seg(0xE1, []byte("http://ns.adobe.com/xap/1.0/\x00<x:xmpmeta>"+secretXMP+" GPSLatitude 12.3</x:xmpmeta>"))...)
	ins = append(ins, seg(0xED, []byte("Photoshop 3.0\x008BIM"+secretIPTC))...)
	ins = append(ins, seg(0xFE, []byte(secretComment))...)
	ins = append(ins, seg(0xE2, append([]byte("MPF\x00"), make([]byte, 40)...))...)
	if s.adobe {
		ins = append(ins, seg(0xEE, []byte("Adobe\x00\x64\x00\x00\x00\x00\x01"))...)
	}
	if s.profile != nil {
		ins = append(ins, seg(0xE2, append([]byte("ICC_PROFILE\x00\x01\x01"), s.profile...))...)
	}
	for _, e := range s.extra {
		ins = append(ins, e...)
	}
	out := append(append(append([]byte{}, enc[:2]...), ins...), enc[2:]...)
	if s.motion {
		out = append(out, []byte("\x00\x00\x00\x18ftypmp42"+secretClip)...)
		out = append(out, make([]byte, 5000)...)
		out = append(out, enc...) // a second JPEG, as MPF lists
	}
	return out
}

// fakeICC is a profile header that says RGB, which is all the code looks at.
func fakeICC() []byte {
	p := make([]byte, 200)
	copy(p[16:], "RGB ")
	copy(p[36:], "acsp")
	return p
}

// ---- PNG ----

func chunk(name string, data []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	b = append(b, name...)
	b = append(b, data...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:]))
}

func makePNG(t testing.TB, w, h int, exif *exifSpec, trailing bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, scene(w, h)); err != nil {
		t.Fatal(err)
	}
	enc := buf.Bytes()
	// after IHDR (8 + 25 bytes)
	var ins []byte
	ins = append(ins, chunk("tEXt", []byte("Comment\x00"+secretText+" GPSLatitude"))...)
	ins = append(ins, chunk("zTXt", []byte("k\x00\x00x"))...)
	ins = append(ins, chunk("iTXt", []byte("k\x00\x00\x00\x00\x00"+secretText))...)
	ins = append(ins, chunk("tIME", []byte{0x07, 0xe8, 1, 2, 3, 4, 5})...)
	ins = append(ins, chunk("pHYs", make([]byte, 9))...)
	ins = append(ins, chunk("gAMA", []byte{0, 1, 0x8a, 0xc0})...)
	if exif != nil {
		ins = append(ins, chunk("eXIf", buildExif(*exif))...)
	}
	out := append(append(append([]byte{}, enc[:33]...), ins...), enc[33:]...)
	if trailing {
		out = append(out, []byte(secretClip)...)
	}
	return out
}

// ---- WebP ----

type bitWriter struct {
	b   []byte
	acc uint64
	n   uint
}

func (w *bitWriter) put(v uint64, bits uint) {
	w.acc |= v << w.n
	w.n += bits
	for w.n >= 8 {
		w.b = append(w.b, byte(w.acc))
		w.acc >>= 8
		w.n -= 8
	}
}

func (w *bitWriter) bytes() []byte {
	if w.n > 0 {
		w.b = append(w.b, byte(w.acc))
		w.acc, w.n = 0, 0
	}
	return w.b
}

// vp8l is a lossless bitstream for a single colour, at any size: every prefix
// code has one symbol, so the pixels take no bits at all.
func vp8l(w, h int, c color.NRGBA, alpha bool) []byte {
	b := &bitWriter{}
	b.put(0x2f, 8)
	b.put(uint64(w-1), 14)
	b.put(uint64(h-1), 14)
	if alpha {
		b.put(1, 1)
	} else {
		b.put(0, 1)
	}
	b.put(0, 3)
	b.put(0, 1) // no transform
	b.put(0, 1) // no colour cache
	b.put(0, 1) // no meta prefix codes
	for _, sym := range []uint8{c.G, c.R, c.B, c.A} {
		b.put(1, 1) // simple code
		b.put(0, 1) // one symbol
		b.put(1, 1) // in 8 bits
		b.put(uint64(sym), 8)
	}
	b.put(1, 1)
	b.put(0, 1)
	b.put(0, 1) // distance code: symbol 0 in one bit
	b.put(0, 1)
	return b.bytes()
}

func riffChunk(tag string, data []byte) []byte {
	b := append([]byte(tag), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(data)))
	b = append(b, data...)
	if len(data)%2 == 1 {
		b = append(b, 0)
	}
	return b
}

func riff(chunks ...[]byte) []byte {
	body := []byte("WEBP")
	for _, c := range chunks {
		body = append(body, c...)
	}
	b := append([]byte("RIFF"), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(body)))
	return append(b, body...)
}

func vp8x(flags byte, w, h int) []byte {
	return riffChunk("VP8X", []byte{flags, 0, 0, 0, byte(w - 1), byte((w - 1) >> 8), byte((w - 1) >> 16), byte(h - 1), byte((h - 1) >> 8), byte((h - 1) >> 16)})
}

// makeWebP is a lossless image with EXIF, XMP and a colour profile, trailing data if asked.
func makeWebP(w, h int, exif *exifSpec, trailing bool) []byte {
	chunks := [][]byte{vp8x(0x20|0x08|0x04, w, h), riffChunk("ICCP", fakeICC()), riffChunk("VP8L", vp8l(w, h, color.NRGBA{200, 100, 50, 255}, false))}
	if exif != nil {
		chunks = append(chunks, riffChunk("EXIF", buildExif(*exif)))
	} else {
		chunks = append(chunks, riffChunk("EXIF", []byte(secretMake)))
	}
	chunks = append(chunks, riffChunk("XMP ", []byte("<x:xmpmeta>"+secretXMP+" GPSLatitude</x:xmpmeta>")))
	b := riff(chunks...)
	if trailing {
		b = append(b, []byte(secretClip)...)
	}
	return b
}

func containsSecret(b []byte) string {
	for _, s := range secrets {
		if bytes.Contains(b, []byte(s)) {
			return s
		}
	}
	return ""
}

func chunkCRC(b []byte) uint32 { return crc32.ChecksumIEEE(b) }

func deflate(b []byte) []byte {
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}
