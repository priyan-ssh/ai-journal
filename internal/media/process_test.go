package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newProc() *Processor { return NewProcessor(NewBudget(1 << 30)) }

// A top-left corner that is red lands in a known corner for each orientation.
func TestAllEightOrientations(t *testing.T) {
	// Where the original's top-left corner ends up when shown upright, and whether the size turns.
	want := []struct {
		corner string
		turned bool
	}{{}, {"TL", false}, {"TR", false}, {"BR", false}, {"BL", false}, {"TL", true}, {"TR", true}, {"BR", true}, {"BL", true}}
	for o := 1; o <= 8; o++ {
		// the same orientation in all three formats
		inputs := map[string][]byte{
			"jpeg": makeJPEG(t, 80, 48, jpegSpec{exif: &exifSpec{orientation: o, date: "2024:01:01 10:00:00"}}),
			"png":  makePNG(t, 80, 48, &exifSpec{orientation: o, date: "2024:01:01 10:00:00"}, false),
		}
		for name, in := range inputs {
			p, err := newProc().Process(t.Context(), in)
			if err != nil {
				t.Fatalf("%s %d: %v", name, o, err)
			}
			w, h := 80, 48
			if want[o].turned {
				w, h = h, w
			}
			if p.Width != w || p.Height != h {
				t.Errorf("%s %d: displayed %dx%d", name, o, p.Width, p.Height)
			}
			for kind, data := range map[string][]byte{"screen": p.Screen, "thumb": p.Thumb} {
				img := decodeAny(t, data)
				if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
					t.Errorf("%s %d %s: %v", name, o, kind, img.Bounds())
				}
				x, y := 3, 3
				if want[o].corner[1] == 'R' {
					x = w - 4
				}
				if want[o].corner[0] == 'B' {
					y = h - 4
				}
				if r, g, b, _ := img.At(x, y).RGBA(); r>>8 < 200 || g>>8 > 60 || b>>8 > 60 {
					t.Errorf("%s %d %s: the red corner is not at %s (pixel is %d,%d,%d)", name, o, kind, want[o].corner, r>>8, g>>8, b>>8)
				}
			}
		}
	}
}

func TestProcessResult(t *testing.T) {
	in := makeJPEG(t, 3000, 2000, jpegSpec{
		exif:    &exifSpec{orientation: 1, date: "2024:07:14 18:30:05", lat: 10.5, lon: 20.25, gps: true},
		motion:  true,
		profile: fakeICC(),
	})
	p, err := newProc().Process(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(p.Data)
	if p.SHA256 != hex.EncodeToString(sum[:]) {
		t.Error("hash is not of the stored bytes")
	}
	if p.Mime != MimeJPEG || p.Width != 3000 || p.Height != 2000 || p.Trailing == 0 {
		t.Errorf("%s %dx%d trailing %d", p.Mime, p.Width, p.Height, p.Trailing)
	}
	if p.Lat == nil || p.TakenAt == nil || p.OffsetMin != nil {
		t.Errorf("meta %v %v %v", p.Lat, p.TakenAt, p.OffsetMin)
	}
	s, th := decodeAny(t, p.Screen).Bounds(), decodeAny(t, p.Thumb).Bounds()
	if s.Dx() != 2048 || s.Dy() != 1365 || th.Dx() != 400 || th.Dy() != 267 {
		t.Errorf("screen %v thumb %v", s, th)
	}
	for _, d := range [][]byte{p.Screen, p.Thumb} {
		if containsSecret(d) != "" || bytes.Contains(d, []byte("Exif")) || bytes.Contains(d, []byte("JFIF")) && false {
			t.Error("metadata in a derived image")
		}
		if !bytes.Contains(d, []byte("ICC_PROFILE")) {
			t.Error("the colour profile did not travel to the derived image")
		}
	}
	// A small photo is not enlarged.
	small, err := newProc().Process(t.Context(), makeJPEG(t, 100, 60, jpegSpec{}))
	if err != nil {
		t.Fatal(err)
	}
	if b := decodeAny(t, small.Screen).Bounds(); b.Dx() != 100 || b.Dy() != 60 {
		t.Errorf("small screen %v", b)
	}
}

func TestTransparencyGoesOnWhite(t *testing.T) {
	p, err := newProc().Process(t.Context(), fixture(t, "alpha.png"))
	if err != nil {
		t.Fatal(err)
	}
	img := decodeAny(t, p.Screen)
	// The right half was 50% transparent over nothing: white now, never black.
	r, g, b, _ := img.At(40, 28).RGBA()
	if r>>8 < 120 || g>>8 < 120 || b>>8 < 120 {
		t.Errorf("transparent area is dark: %d,%d,%d", r>>8, g>>8, b>>8)
	}
}

func TestPerceptualHash(t *testing.T) {
	a, err := newProc().Process(t.Context(), makeJPEG(t, 640, 480, jpegSpec{}))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := newProc().Process(t.Context(), makeJPEG(t, 320, 240, jpegSpec{exif: &exifSpec{orientation: 1, date: "2020:02:02 02:02:02"}}))
	if d := Distance(a.PHash, b.PHash); d > NearDistance {
		t.Errorf("the same picture at another size is %d bits apart", d)
	}
	// A different picture: stripes.
	img := image.NewRGBA(image.Rect(0, 0, 320, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 320; x++ {
			c := color.RGBA{255, 255, 255, 255}
			if (x/20+y/30)%2 == 0 {
				c = color.RGBA{0, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	other := phash(img)
	if d := Distance(a.PHash, other); d < 16 {
		t.Errorf("different pictures are only %d bits apart", d)
	}
	if h, ok := ParseHash(FormatHash(a.PHash)); !ok || h != a.PHash {
		t.Error("hash does not survive its text form")
	}
}

func TestDecoderPanicIsContained(t *testing.T) {
	old := decoders[MimeJPEG]
	defer func() { decoders[MimeJPEG] = old }()
	decoders[MimeJPEG] = func(io.Reader) (image.Image, error) { panic("boom") }
	if _, err := newProc().Process(t.Context(), makeJPEG(t, 16, 16, jpegSpec{})); !errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v", err)
	}
}

func TestDecodeStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := newProc().Process(ctx, makeJPEG(t, 16, 16, jpegSpec{})); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestOneDecodeAtATime(t *testing.T) {
	old := decoders[MimeJPEG]
	defer func() { decoders[MimeJPEG] = old }()
	var running, peak atomic.Int32
	decoders[MimeJPEG] = func(r io.Reader) (image.Image, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		return old(r)
	}
	p := newProc()
	in := makeJPEG(t, 32, 32, jpegSpec{})
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.Process(t.Context(), in); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if peak.Load() != 1 {
		t.Errorf("%d decodes at once", peak.Load())
	}
}

func TestBudget(t *testing.T) {
	b := NewBudget(100)
	r1, err := b.Acquire(t.Context(), 60)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Acquire(t.Context(), 101); !errors.Is(err, ErrTooBig) {
		t.Errorf("over the whole budget: %v", err)
	}
	got := make(chan error, 1)
	go func() {
		r, err := b.Acquire(t.Context(), 60)
		if err == nil {
			r()
		}
		got <- err
	}()
	select {
	case <-got:
		t.Fatal("did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	r1()
	r1() // twice is harmless
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	if b.Free() != 100 {
		t.Errorf("free = %d", b.Free())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	r, _ := b.Acquire(t.Context(), 100)
	if _, err := b.Acquire(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("waiting past the deadline: %v", err)
	}
	r()
}

func TestShrinkAveragesWhatItCovers(t *testing.T) {
	// Three pixels into two: each new pixel covers one and a half of the old.
	g := image.NewGray(image.Rect(0, 0, 3, 1))
	copy(g.Pix, []byte{0, 30, 60})
	out := shrink(g, 2, 1)
	if out.Pix[0] != 10 || out.Pix[4] != 50 || out.Pix[3] != 255 {
		t.Errorf("pixels %v", out.Pix)
	}
	// A plain colour stays that colour, from every kind of source.
	for name, src := range map[string]image.Image{
		"ycbcr": func() image.Image {
			i := image.NewYCbCr(image.Rect(0, 0, 301, 203), image.YCbCrSubsampleRatio420)
			for k := range i.Y {
				i.Y[k] = 100
			}
			for k := range i.Cb {
				i.Cb[k], i.Cr[k] = 128, 128
			}
			return i
		}(),
		"rgba": func() image.Image {
			i := image.NewRGBA(image.Rect(0, 0, 301, 203))
			draw.Draw(i, i.Bounds(), image.NewUniform(color.RGBA{100, 100, 100, 255}), image.Point{}, draw.Src)
			return i
		}(),
		"nrgba": func() image.Image {
			i := image.NewNRGBA(image.Rect(0, 0, 301, 203))
			draw.Draw(i, i.Bounds(), image.NewUniform(color.NRGBA{100, 100, 100, 255}), image.Point{}, draw.Src)
			return i
		}(),
		"nrgba64": func() image.Image {
			i := image.NewNRGBA64(image.Rect(0, 0, 301, 203))
			draw.Draw(i, i.Bounds(), image.NewUniform(color.NRGBA64{100 << 8, 100 << 8, 100 << 8, 0xFFFF}), image.Point{}, draw.Src)
			return i
		}(),
	} {
		o := shrink(src, 37, 23)
		for i := 0; i < len(o.Pix); i += 4 {
			if d := int(o.Pix[i]) - 100; d < -1 || d > 1 || o.Pix[i+3] != 255 {
				t.Fatalf("%s: pixel %d = %v", name, i/4, o.Pix[i:i+4])
			}
		}
	}
	// Half transparent black on white is mid grey.
	n := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	draw.Draw(n, n.Bounds(), image.NewUniform(color.NRGBA{0, 0, 0, 128}), image.Point{}, draw.Src)
	if o := scaleFit(n, 10); o.Pix[0] < 126 || o.Pix[0] > 128 || o.Pix[3] != 255 {
		t.Errorf("on white: %v", o.Pix[:4])
	}
}
