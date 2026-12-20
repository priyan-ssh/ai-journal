package media

import (
	"bytes"
	"testing"
)

// Run longer with, for example:  go test -fuzz=FuzzClean -fuzztime=2m ./internal/media
// The seeds run as ordinary tests.

func seedCorpus(f *testing.F) {
	t := testing.TB(f)
	f.Add(makeJPEG(t, 32, 24, jpegSpec{exif: &exifSpec{orientation: 6, date: "2024:07:14 18:30:05", lat: 1, lon: 2, gps: true}, motion: true, profile: fakeICC(), adobe: true}))
	f.Add(makePNG(t, 16, 16, &exifSpec{orientation: 3, date: "2024:07:14 18:30:05"}, true))
	f.Add(makeWebP(16, 16, &exifSpec{orientation: 8, date: "2024:07:14 18:30:05"}, true))
	for _, n := range []string{"prog420.jpg", "rst.jpg", "cmyk.jpg", "interlaced.png", "pal.png", "lossy.webp", "lossyalpha.webp"} {
		f.Add(fixture(t, n))
	}
	f.Add([]byte{})
	f.Add([]byte("RIFF\x04\x00\x00\x00WEBP"))
}

// FuzzClean: nothing may panic or hang, and what is accepted is stable: cleaning
// the result again changes nothing, and it never holds more than a few bytes
// beyond the input.
func FuzzClean(f *testing.F) {
	seedCorpus(f)
	f.Fuzz(func(t *testing.T, in []byte) {
		c, err := clean(in)
		if err != nil {
			return
		}
		if len(c.data) > len(in)+64 {
			t.Fatalf("grew from %d to %d", len(in), len(c.data))
		}
		c2, err := clean(c.data)
		if err != nil {
			t.Fatalf("the output is not accepted: %v", err)
		}
		if !bytes.Equal(c.data, c2.data) || c2.trailing != 0 || c2.orientation != c.orientation {
			t.Fatal("cleaning is not stable")
		}
	})
}

func FuzzParseExif(f *testing.F) {
	f.Add(buildExif(exifSpec{orientation: 6, date: "2024:07:14 18:30:05", offset: "+05:30", lat: 48.85, lon: -2.29, gps: true}))
	f.Add(orientationTIFF(3))
	f.Add([]byte("MM\x00*\x00\x00\x00\x08\x00\x01"))
	f.Fuzz(func(t *testing.T, b []byte) {
		info := parseExif(b)
		if info.orientation < 1 || info.orientation > 8 {
			t.Fatalf("orientation %d", info.orientation)
		}
		if info.lat != nil && (*info.lat < -90 || *info.lat > 90 || *info.lon < -180 || *info.lon > 180) {
			t.Fatal("coordinates out of range")
		}
	})
}

func FuzzDecryptStream(f *testing.F) {
	key := bytes.Repeat([]byte{7}, 32)
	var buf bytes.Buffer
	encryptStream(&buf, bytes.NewReader(bytes.Repeat([]byte("x"), 70000)), key, id1, KindOriginal)
	f.Add(buf.Bytes())
	f.Fuzz(func(t *testing.T, b []byte) {
		var n int
		err := decryptStream(bytes.NewReader(b), key, id1, KindOriginal, func(p []byte) error { n += len(p); return nil })
		if err == nil && !bytes.Equal(b, buf.Bytes()) {
			t.Fatal("a file that was not made by the encryptor was accepted")
		}
	})
}

// FuzzProcess runs the decoders too, on inputs that clean accepted.
func FuzzProcess(f *testing.F) {
	seedCorpus(f)
	p := NewProcessor(NewBudget(1 << 30))
	f.Fuzz(func(t *testing.T, in []byte) {
		if c, err := clean(in); err != nil || c.decodeBytes > 64<<20 {
			return // the size limits are tested elsewhere; the fuzzer should not spend its time on them
		}
		p.Process(t.Context(), in) // any error is fine; a panic or a hang is not
	})
}
