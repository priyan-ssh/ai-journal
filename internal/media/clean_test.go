package media

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"golang.org/x/image/webp"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(fixtures[name])
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// samePixels decodes both files and requires every pixel to be identical.
func samePixels(t *testing.T, a, b []byte) {
	t.Helper()
	ia, ib := decodeAny(t, a), decodeAny(t, b)
	if ia.Bounds() != ib.Bounds() {
		t.Fatalf("bounds %v and %v", ia.Bounds(), ib.Bounds())
	}
	bd := ia.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			r1, g1, b1, a1 := ia.At(x, y).RGBA()
			r2, g2, b2, a2 := ib.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				t.Fatalf("pixel %d,%d differs", x, y)
			}
		}
	}
}

func decodeAny(t *testing.T, b []byte) image.Image {
	t.Helper()
	var img image.Image
	var err error
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8}):
		img, err = jpeg.Decode(bytes.NewReader(b))
	case bytes.HasPrefix(b, pngSig):
		img, err = png.Decode(bytes.NewReader(b))
	default:
		img, err = webp.Decode(bytes.NewReader(b))
	}
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return img
}

func TestJPEGRichMetadata(t *testing.T) {
	in := makeJPEG(t, 64, 48, jpegSpec{
		exif:    &exifSpec{orientation: 6, date: "2024:07:14 18:30:05", offset: "+05:30", lat: 48.8584, lon: -2.2945, gps: true},
		motion:  true,
		profile: fakeICC(),
		adobe:   true,
	})
	if s := containsSecret(in); s == "" {
		t.Fatal("the test input has no secrets")
	}
	c, err := clean(in)
	if err != nil {
		t.Fatal(err)
	}
	if s := containsSecret(c.data); s != "" {
		t.Errorf("%q survived", s)
	}
	if bytes.Contains(c.data, []byte("ftyp")) || c.trailing < 5000 {
		t.Errorf("the motion clip survived or was not counted (trailing %d)", c.trailing)
	}
	if !bytes.HasSuffix(c.data, []byte{0xFF, 0xD9}) {
		t.Error("does not end at the end of the image")
	}
	if c.orientation != 6 || c.w != 64 || c.h != 48 {
		t.Errorf("orientation %d, size %dx%d", c.orientation, c.w, c.h)
	}
	if w, h := c.displayed(); w != 48 || h != 64 {
		t.Errorf("displayed %dx%d", w, h)
	}
	m := c.meta
	if m.takenAt == nil || m.takenAt.Format("2006-01-02T15:04:05") != "2024-07-14T18:30:05" || m.offsetMin == nil || *m.offsetMin != 330 {
		t.Errorf("date %v offset %v", m.takenAt, m.offsetMin)
	}
	if m.lat == nil || m.lon == nil || abs(*m.lat-48.8584) > 1e-4 || abs(*m.lon+2.2945) > 1e-4 {
		t.Errorf("gps %v %v", m.lat, m.lon)
	}
	if len(c.icc) != 200 {
		t.Errorf("profile length %d", len(c.icc))
	}
	// What remains: JFIF without the thumbnail, one EXIF with only the orientation, the profile and Adobe.
	segs := jpegSegments(t, c.data)
	if strings.Join(segs, " ") != "E0 E1 EE E2 DB C0 C4 DA" {
		t.Errorf("segments %v", segs)
	}
	re := parseExif(exifOf(t, c.data))
	if re.orientation != 6 || re.takenAt != nil || re.lat != nil {
		t.Errorf("the kept EXIF holds more than the orientation: %+v", re)
	}
	for _, s := range segs {
		if s == "ED" || s == "FE" {
			t.Errorf("segment %s kept", s)
		}
	}
	samePixels(t, in, c.data)
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// jpegSegments lists the markers before the first scan's data, as hex.
func jpegSegments(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	for i := 2; i+4 <= len(b); {
		if b[i] != 0xFF {
			t.Fatalf("not a marker at %d", i)
		}
		m := b[i+1]
		out = append(out, strings.ToUpper(string("0123456789abcdef"[m>>4])+string("0123456789abcdef"[m&15])))
		if m == 0xD9 {
			break
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		i += 2 + n
		if m == 0xDA { // skip the entropy-coded data
			for i+1 < len(b) && !(b[i] == 0xFF && b[i+1] != 0 && !(b[i+1] >= 0xD0 && b[i+1] <= 0xD7)) {
				i++
			}
		}
	}
	return out
}

func exifOf(t *testing.T, b []byte) []byte {
	t.Helper()
	i := bytes.Index(b, []byte("Exif\x00\x00"))
	if i < 0 {
		t.Fatal("no EXIF")
	}
	return b[i+6 : i+6+26]
}

func TestJPEGVariantsKeepPixels(t *testing.T) {
	for _, name := range []string{"prog420.jpg", "prog444.jpg", "rst.jpg", "gray.jpg", "h2v1.jpg", "cmyk.jpg"} {
		t.Run(name, func(t *testing.T) {
			in := fixture(t, name)
			// Add everything that must go, at the front, with a motion clip and fill bytes.
			noisy := append([]byte{0xFF, 0xD8}, seg(0xFE, []byte(secretComment))...)
			noisy = append(noisy, 0xFF, 0xFF, 0xFF) // fill bytes before the next marker
			noisy = append(noisy, in[2:]...)
			noisy = append(noisy, []byte("trailing "+secretClip)...)
			c, err := clean(noisy)
			if err != nil {
				t.Fatal(err)
			}
			if containsSecret(c.data) != "" {
				t.Error("a secret survived")
			}
			samePixels(t, in, c.data)
			// A second clean changes nothing: the output is its own fixed point.
			c2, err := clean(c.data)
			if err != nil || !bytes.Equal(c.data, c2.data) || c2.trailing != 0 {
				t.Errorf("not idempotent: %v", err)
			}
			if name == "cmyk.jpg" && !bytes.Contains(c.data, []byte("Adobe")) {
				t.Error("the Adobe colour flag was dropped")
			}
			if name == "prog420.jpg" || name == "prog444.jpg" {
				scans := 0
				for _, s := range jpegSegments(t, c.data) {
					if s == "DA" {
						scans++
					}
				}
				if scans < 2 {
					t.Errorf("progressive file has %d scans", scans)
				}
			}
			if name == "rst.jpg" && !bytes.Contains(c.data, []byte{0xFF, 0xD0}) {
				t.Error("restart markers are gone")
			}
		})
	}
}

func TestJPEGRefusals(t *testing.T) {
	good := makeJPEG(t, 32, 32, jpegSpec{})
	sof := bytes.Index(good, []byte{0xFF, 0xC0})
	cases := map[string][]byte{
		"cut in the data":   good[:len(good)/2],
		"no end":            good[:len(good)-2],
		"just a header":     good[:4],
		"arithmetic coding": bytes.Replace(good, []byte{0xFF, 0xC0}, []byte{0xFF, 0xC9}, 1),
		"lossless":          bytes.Replace(good, []byte{0xFF, 0xC0}, []byte{0xFF, 0xC3}, 1),
		"12 bit":            append(append(append([]byte{}, good[:sof+4]...), 12), good[sof+5:]...),
		"zero width":        append(append(append([]byte{}, good[:sof+7]...), 0, 0), good[sof+9:]...),
		"reserved marker":   append(append([]byte{}, good[:2]...), append(seg(0xF5, []byte{1}), good[2:]...)...),
		"garbage between":   append(append([]byte{}, good[:2]...), append([]byte{1, 2, 3}, good[2:]...)...),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := clean(in); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestPNGRichMetadata(t *testing.T) {
	in := makePNG(t, 40, 30, &exifSpec{orientation: 3, date: "2023:01:02 03:04:05", lat: -33.8, lon: 151.2, gps: true}, true)
	c, err := clean(in)
	if err != nil {
		t.Fatal(err)
	}
	if s := containsSecret(c.data); s != "" {
		t.Errorf("%q survived", s)
	}
	if c.trailing != len(secretClip) {
		t.Errorf("trailing %d", c.trailing)
	}
	if got := pngChunks(t, c.data); strings.Join(got, " ") != "IHDR gAMA eXIf IDAT IEND" {
		t.Errorf("chunks %v", got)
	}
	if c.orientation != 3 || c.meta.lat == nil || *c.meta.lat > -33.7 || *c.meta.lon < 151.1 {
		t.Errorf("meta %+v", c.meta)
	}
	if re := parseExif(pngChunkData(t, c.data, "eXIf")); re.orientation != 3 || re.takenAt != nil || re.lat != nil {
		t.Errorf("kept EXIF %+v", re)
	}
	samePixels(t, in, c.data)
}

func pngChunks(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	for i := 8; i+12 <= len(b); {
		n := int(binary.BigEndian.Uint32(b[i:]))
		name := string(b[i+4 : i+8])
		if len(out) == 0 || out[len(out)-1] != name {
			out = append(out, name)
		}
		i += 12 + n
	}
	return out
}

func pngChunkData(t *testing.T, b []byte, name string) []byte {
	t.Helper()
	for i := 8; i+12 <= len(b); {
		n := int(binary.BigEndian.Uint32(b[i:]))
		if string(b[i+4:i+8]) == name {
			return b[i+8 : i+8+n]
		}
		i += 12 + n
	}
	t.Fatalf("no %s chunk", name)
	return nil
}

func TestPNGVariantsKeepPixels(t *testing.T) {
	for _, name := range []string{"interlaced.png", "depth16.png", "pal.png", "alpha.png"} {
		t.Run(name, func(t *testing.T) {
			in := fixture(t, name)
			c, err := clean(in)
			if err != nil {
				t.Fatal(err)
			}
			samePixels(t, in, c.data)
		})
	}
	// A profile and transparency are colour data and stay.
	in := makePNG(t, 8, 8, nil, false)
	prof := append([]byte("p\x00\x00"), deflate(fakeICC())...)
	in = bytes.Replace(in, chunk("gAMA", []byte{0, 1, 0x8a, 0xc0}), append(chunk("iCCP", prof), chunk("tRNS", nil)...), 1)
	c, err := clean(in)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pngChunks(t, c.data), " "); got != "IHDR iCCP tRNS IDAT IEND" || len(c.icc) != 200 {
		t.Errorf("chunks %s, profile %d", got, len(c.icc))
	}
}

func TestPNGRefusals(t *testing.T) {
	good := makePNG(t, 16, 16, nil, false)
	flip := func(i int) []byte { b := bytes.Clone(good); b[i] ^= 1; return b }
	idat := bytes.Index(good, []byte("IDAT"))
	cases := map[string][]byte{
		"animated":         bytes.Replace(good, []byte("IDAT"), []byte("IDAT"), 1),
		"bad checksum":     flip(idat + 6),
		"cut":              good[:len(good)-20],
		"no end":           good[:len(good)-12],
		"unknown critical": append(append([]byte{}, good[:33]...), append(chunk("ABCD", []byte{1}), good[33:]...)...),
		"no header":        good[8:],
		"split data":       nil,
	}
	delete(cases, "split data")
	anim := append(append([]byte{}, good[:33]...), append(chunk("acTL", make([]byte, 8)), good[33:]...)...)
	if _, err := clean(anim); !errors.Is(err, ErrAnimated) {
		t.Errorf("animated PNG: %v", err)
	}
	delete(cases, "animated")
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := clean(in); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestWebPRichMetadata(t *testing.T) {
	in := makeWebP(40, 30, &exifSpec{orientation: 8, date: "2022:05:06 07:08:09", lat: 35.6, lon: 139.7, gps: true}, true)
	c, err := clean(in)
	if err != nil {
		t.Fatal(err)
	}
	if s := containsSecret(c.data); s != "" {
		t.Errorf("%q survived", s)
	}
	if got := webpChunks(t, c.data); strings.Join(got, " ") != "VP8X ICCP VP8L EXIF" {
		t.Errorf("chunks %v", got)
	}
	if c.orientation != 8 || c.trailing != len(secretClip) || c.meta.lat == nil || len(c.icc) != 200 {
		t.Errorf("orientation %d trailing %d meta %+v", c.orientation, c.trailing, c.meta)
	}
	flags := c.data[20]
	if flags&0x20 == 0 || flags&0x08 == 0 || flags&0x04 != 0 || flags&0x02 != 0 {
		t.Errorf("VP8X flags %08b", flags)
	}
	if w, h := c.displayed(); w != 30 || h != 40 {
		t.Errorf("displayed %dx%d", w, h)
	}
	samePixels(t, in, c.data)
}

func webpChunks(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	if len(b) < 12 || int(binary.LittleEndian.Uint32(b[4:]))+8 != len(b) {
		t.Fatalf("RIFF size %d for %d bytes", binary.LittleEndian.Uint32(b[4:]), len(b))
	}
	for i := 12; i+8 <= len(b); {
		n := int(binary.LittleEndian.Uint32(b[i+4:]))
		out = append(out, string(b[i:i+4]))
		i += 8 + n + n&1
	}
	return out
}

func TestWebPVariants(t *testing.T) {
	for _, name := range []string{"lossy.webp", "lossless.webp", "lossyalpha.webp", "losslessalpha.webp"} {
		t.Run(name, func(t *testing.T) {
			in := fixture(t, name)
			c, err := clean(in)
			if err != nil {
				t.Fatal(err)
			}
			samePixels(t, in, c.data)
			if bytes.Contains(in[12:], []byte("ALPH")) && !bytes.Contains(c.data, []byte("ALPH")) {
				t.Error("alpha plane dropped")
			}
			// With an orientation added to a plain file, VP8X is made, with alpha set where it applies.
			e := append(bytes.Clone(in), riffChunk("EXIF", buildExif(exifSpec{orientation: 5, date: "2020:01:01 00:00:00"}))...)
			binary.LittleEndian.PutUint32(e[4:], uint32(len(e)-8))
			c2, err := clean(e)
			if err != nil {
				t.Fatal(err)
			}
			if c2.orientation != 5 {
				t.Fatalf("orientation %d", c2.orientation)
			}
			samePixels(t, in, c2.data)
			wantAlpha := strings.Contains(name, "alpha")
			if got := c2.data[20]&0x10 != 0; got != wantAlpha {
				t.Errorf("alpha flag %v, want %v", got, wantAlpha)
			}
		})
	}
}

func TestWebPRefusals(t *testing.T) {
	good := makeWebP(16, 16, nil, false)
	anim := bytes.Clone(good)
	anim[20] |= 0x02
	if _, err := clean(anim); !errors.Is(err, ErrAnimated) {
		t.Errorf("animated flag: %v", err)
	}
	withANMF := riff(vp8x(0x02, 16, 16), riffChunk("ANIM", make([]byte, 6)), riffChunk("ANMF", make([]byte, 20)))
	if _, err := clean(withANMF); !errors.Is(err, ErrAnimated) {
		t.Errorf("ANMF: %v", err)
	}
	canvas := riff(vp8x(0, 20, 16), riffChunk("VP8L", vp8l(16, 16, color.NRGBA{}, false)))
	cases := map[string][]byte{
		"cut":          good[:len(good)-30],
		"bad canvas":   canvas,
		"no image":     riff(vp8x(0, 16, 16)),
		"two images":   riff(riffChunk("VP8L", vp8l(4, 4, color.NRGBA{}, false)), riffChunk("VP8L", vp8l(4, 4, color.NRGBA{}, false))),
		"short riff":   bytes.Replace(good, good[4:8], []byte{3, 0, 0, 0}, 1),
		"bad lossless": riff(riffChunk("VP8L", []byte{1, 2, 3, 4, 5, 6})),
		"bad lossy":    riff(riffChunk("VP8 ", make([]byte, 12))),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := clean(in); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestNotImages(t *testing.T) {
	cases := map[string][]byte{
		"HEIC":      append([]byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"), make([]byte, 100)...),
		"AVIF":      append([]byte("\x00\x00\x00\x1cftypavif\x00\x00\x00\x00mif1avif"), make([]byte, 100)...),
		"MP4":       append([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), make([]byte, 100)...),
		"GIF":       []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"),
		"SVG":       []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`),
		"TIFF/DNG":  []byte("II*\x00\x08\x00\x00\x00\x00\x00\x00\x00"),
		"TIFF BE":   []byte("MM\x00*\x00\x00\x00\x08\x00\x00\x00\x00"),
		"HTML":      []byte("<!doctype html><script>alert(1)</script>"),
		"empty":     nil,
		"one byte":  {0xFF},
		"RIFF WAVE": []byte("RIFF\x24\x00\x00\x00WAVEfmt "),
		"BMP":       []byte("BM\x1e\x00\x00\x00\x00\x00\x00\x00\x1a\x00\x00\x00"),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := clean(in); !errors.Is(err, ErrUnsupported) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestDimensionLimits(t *testing.T) {
	// A header that promises a huge picture, with almost no data behind it.
	jpg := makeJPEG(t, 16, 16, jpegSpec{})
	sof := bytes.Index(jpg, []byte{0xFF, 0xC0})
	binary.BigEndian.PutUint16(jpg[sof+5:], 60000)
	binary.BigEndian.PutUint16(jpg[sof+7:], 60000)
	if _, err := clean(jpg); !errors.Is(err, ErrTooBig) {
		t.Errorf("JPEG: %v", err)
	}
	pg := makePNG(t, 8, 8, nil, false)
	binary.BigEndian.PutUint32(pg[16:], 30000)
	binary.BigEndian.PutUint32(pg[20:], 30000)
	binary.BigEndian.PutUint32(pg[29:], crc(pg[12:29]))
	if _, err := clean(pg); !errors.Is(err, ErrTooBig) {
		t.Errorf("PNG: %v", err)
	}
	wp := riff(riffChunk("VP8L", vp8l(16383, 16383, color.NRGBA{}, false)))
	if _, err := clean(wp); !errors.Is(err, ErrTooBig) {
		t.Errorf("WebP: %v", err)
	}
	// 40 MP is fine, and costs nothing to look at.
	ok := riff(riffChunk("VP8L", vp8l(7296, 5472, color.NRGBA{}, false)))
	if c, err := clean(ok); err != nil || c.w != 7296 || c.h != 5472 {
		t.Errorf("40 MP: %v", err)
	}
}

func TestWrongDimensionsAreRefused(t *testing.T) {
	// A PNG whose header says 20x20 over data for 10x10.
	p := makePNG(t, 10, 10, nil, false)
	binary.BigEndian.PutUint32(p[16:], 20)
	binary.BigEndian.PutUint32(p[20:], 20)
	binary.BigEndian.PutUint32(p[29:], crc(p[12:29]))
	pr := NewProcessor(NewBudget(1 << 30))
	if _, err := pr.Process(t.Context(), p); !errors.Is(err, ErrCorrupt) {
		t.Errorf("PNG: %v", err)
	}
	// A JPEG cut in the data, and a lossless WebP that claims more than it holds.
	j := makeJPEG(t, 64, 64, jpegSpec{})
	sof := bytes.Index(j, []byte{0xFF, 0xC0})
	binary.BigEndian.PutUint16(j[sof+5:], 500)
	binary.BigEndian.PutUint16(j[sof+7:], 500)
	if _, err := pr.Process(t.Context(), j); !errors.Is(err, ErrCorrupt) {
		t.Errorf("JPEG: %v", err)
	}
	w := riff(vp8x(0, 5000, 5000), riffChunk("VP8L", vp8l(5000, 5000, color.NRGBA{}, false)))
	// The stream is valid for any size, so this one decodes: the point is that it cannot take more than the budget.
	if _, err := NewProcessor(NewBudget(10<<20)).Process(t.Context(), w); !errors.Is(err, ErrTooBig) {
		t.Errorf("WebP over the budget: %v", err)
	}
}

func crc(b []byte) uint32 { return chunkCRC(b) }
