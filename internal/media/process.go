package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"math/bits"
	"slices"
	"time"

	"golang.org/x/image/webp"
)

const (
	screenEdge = 2048
	thumbEdge  = 400
	// NearDistance is how many of the 64 bits of the perceptual hash may differ
	// for two photos to be called near duplicates.
	NearDistance = 6
)

// Photo is an upload that has been checked and cleaned, with what is derived from it.
type Photo struct {
	Mime          string
	Width, Height int    // upright
	Data          []byte // the original without metadata
	SHA256        string // of Data
	Screen, Thumb []byte // JPEG, upright, no metadata
	PHash         uint64
	TakenAt       *time.Time // the camera's wall-clock time, written as if it were UTC
	OffsetMin     *int       // minutes east of UTC at the place, if the camera said
	Lat, Lon      *float64
	Trailing      int // bytes dropped after the end of the image
}

// Processor checks and cleans photos. Decoding is the expensive step, so one
// photo is decoded at a time, within a memory budget of its own: shared with
// requests that wait for a turn to decode, it could never free up.
type Processor struct {
	mem  *Budget
	slot chan struct{}
}

func NewProcessor(mem *Budget) *Processor {
	return &Processor{mem: mem, slot: make(chan struct{}, 1)}
}

// Process refuses anything that is not a whole, ordinary JPEG, PNG or WebP
// image, from its content alone. The pixel data of the result is the original's,
// byte for byte.
func (p *Processor) Process(ctx context.Context, data []byte) (*Photo, error) {
	c, err := clean(data)
	if err != nil {
		return nil, err
	}
	select {
	case p.slot <- struct{}{}:
		defer func() { <-p.slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release, err := p.mem.Acquire(ctx, c.decodeBytes+int64(len(c.data))/2)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	img, err := decode(ctx, c)
	if err != nil {
		return nil, err
	}
	w, h := c.displayed()
	sum := sha256.Sum256(c.data)
	ph := &Photo{
		Mime: c.mime, Width: w, Height: h, Data: c.data, SHA256: hex.EncodeToString(sum[:]),
		TakenAt: c.meta.takenAt, OffsetMin: c.meta.offsetMin, Lat: c.meta.lat, Lon: c.meta.lon, Trailing: c.trailing,
	}
	var err2 error
	ph.Screen, ph.Thumb, ph.PHash, err2 = derive(img, c.orientation, c.icc)
	if err2 != nil {
		return nil, err2
	}
	return ph, nil
}

// decoders is a variable so that tests can stand in for a decoder that panics or is slow.
var decoders = map[string]func(io.Reader) (image.Image, error){
	MimeJPEG: jpeg.Decode,
	MimePNG:  png.Decode,
	MimeWebP: webp.Decode,
}

// decode runs a decoder that may be slow or may panic on a hostile file. It
// reads from memory only, and stops when ctx ends.
func decode(ctx context.Context, c *cleaned) (img image.Image, err error) {
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, fmt.Errorf("%w: decoder failed", ErrCorrupt)
		}
	}()
	img, err = decoders[c.mime](&ctxReader{ctx, bytes.NewReader(c.data)})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: decoding failed", ErrCorrupt)
	}
	if b := img.Bounds(); b.Dx() != c.w || b.Dy() != c.h {
		return nil, fmt.Errorf("%w: size does not match the header", ErrCorrupt)
	}
	return img, nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// derive makes the screen-sized picture and the thumbnail, upright, as JPEG
// without metadata but with the colour profile, and the perceptual hash.
func derive(src image.Image, orientation int, icc []byte) (screen, thumb []byte, hash uint64, err error) {
	big := orient(scaleFit(src, screenEdge), orientation)
	small := scaleFit(big, thumbEdge)
	if screen, err = encodeJPEG(big, 85, icc); err != nil {
		return
	}
	if thumb, err = encodeJPEG(small, 80, icc); err != nil {
		return
	}
	return screen, thumb, phash(small), nil
}

// scaleFit shrinks src to fit in a square of edge pixels, never enlarges, and
// puts any transparency on white, since JPEG has none.
func scaleFit(src image.Image, edge int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	var dst *image.RGBA
	if m := max(w, h); m > edge {
		dst = shrink(src, max(1, (w*edge+m/2)/m), max(1, (h*edge+m/2)/m))
	} else {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	}
	for i := 0; i < len(dst.Pix); i += 4 {
		if a := dst.Pix[i+3]; a != 255 { // premultiplied: over white adds what is missing
			m := 255 - a
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = dst.Pix[i]+m, dst.Pix[i+1]+m, dst.Pix[i+2]+m, 255
		}
	}
	return dst
}

// span says which source pixels one destination pixel covers, with the share
// of each, so that the average is exact where a pixel is covered only in part.
type span struct {
	from int
	w    []float64
}

func spans(src, dst int) []span {
	out := make([]span, dst)
	for d := range out {
		lo, hi := float64(d)*float64(src)/float64(dst), float64(d+1)*float64(src)/float64(dst)
		first, last := int(lo), min(src-1, int(math.Ceil(hi))-1)
		w := make([]float64, last-first+1)
		for i := range w {
			w[i] = (min(float64(first+i+1), hi) - max(float64(first+i), lo)) / (hi - lo)
		}
		out[d] = span{first, w}
	}
	return out
}

// shrink averages the source pixels each destination pixel covers (a box
// filter: good for reducing, and it needs memory for one row, not the picture;
// the library's scaler holds a float copy of the whole width of the source).
func shrink(src image.Image, w, h int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	cols, rows := spans(sw, w), spans(sh, h)
	row := make([]float64, 4*w) // one source row, reduced to the new width
	acc := make([]float64, 4*w)
	line := make([]uint8, 4*sw) // premultiplied RGBA of one source row
	cached := -1
	reduce := func(y int) {
		if y == cached {
			return
		}
		cached = y
		rowRGBA(src, b.Min.X, b.Min.Y+y, sw, line)
		for x, c := range cols {
			var r, g, bl, a float64
			for i, k := range c.w {
				p := line[4*(c.from+i):]
				r, g, bl, a = r+k*float64(p[0]), g+k*float64(p[1]), bl+k*float64(p[2]), a+k*float64(p[3])
			}
			row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = r, g, bl, a
		}
	}
	for y, r := range rows {
		clear(acc)
		for i, k := range r.w {
			reduce(r.from + i)
			for j := range acc {
				acc[j] += k * row[j]
			}
		}
		out := dst.Pix[y*dst.Stride:]
		for j, v := range acc {
			out[j] = uint8(v + 0.5)
		}
	}
	return dst
}

// rowRGBA writes one row of src as 8-bit premultiplied RGBA.
func rowRGBA(src image.Image, x0, y, n int, out []uint8) {
	switch s := src.(type) {
	case *image.YCbCr:
		for x := 0; x < n; x++ {
			yi, ci := s.YOffset(x0+x, y), s.COffset(x0+x, y)
			r, g, b := color.YCbCrToRGB(s.Y[yi], s.Cb[ci], s.Cr[ci])
			out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = r, g, b, 255
		}
	case *image.RGBA:
		copy(out, s.Pix[s.PixOffset(x0, y):][:4*n])
	case *image.NRGBA:
		for x := 0; x < n; x++ {
			p := s.Pix[s.PixOffset(x0+x, y):]
			a := uint32(p[3])
			out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = uint8((uint32(p[0])*a+127)/255), uint8((uint32(p[1])*a+127)/255), uint8((uint32(p[2])*a+127)/255), p[3]
		}
	case *image.Gray:
		for x := 0; x < n; x++ {
			g := s.Pix[s.PixOffset(x0+x, y)]
			out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = g, g, g, 255
		}
	default:
		for x := 0; x < n; x++ {
			r, g, b, a := src.At(x0+x, y).RGBA()
			out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = uint8(r>>8), uint8(g>>8), uint8(b>>8), uint8(a>>8)
		}
	}
}

// orient turns an image the way its EXIF orientation says, so that it is upright.
func orient(src *image.RGBA, o int) *image.RGBA {
	if o <= 1 || o > 8 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var sx, sy int
			switch o {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			copy(dst.Pix[y*dst.Stride+4*x:y*dst.Stride+4*x+4], src.Pix[sy*src.Stride+4*sx:sy*src.Stride+4*sx+4])
		}
	}
	return dst
}

func encodeJPEG(img *image.RGBA, quality int, icc []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	// Only a profile for RGB data can describe this output.
	if len(icc) < 128 || string(icc[16:20]) != "RGB " {
		return out, nil
	}
	var seg []byte
	count := (len(icc) + 65518) / 65519
	for i := 0; i < count; i++ {
		part := icc[i*65519 : min(len(icc), (i+1)*65519)]
		seg = append(seg, 0xFF, 0xE2, byte((len(part)+16)>>8), byte(len(part)+16))
		seg = append(seg, "ICC_PROFILE\x00"...)
		seg = append(seg, byte(i+1), byte(count))
		seg = append(seg, part...)
	}
	return slices.Concat(out[:2], seg, out[2:]), nil
}

// phash is a 64-bit perceptual hash: the low frequencies of a 32 x 32 grey
// copy, each against the median. Photos that look alike differ in few bits.
func phash(img *image.RGBA) uint64 {
	const n = 32
	var g [n][n]float64
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	for y := 0; y < n; y++ {
		y0, y1 := y*h/n, max((y+1)*h/n, y*h/n+1)
		for x := 0; x < n; x++ {
			x0, x1 := x*w/n, max((x+1)*w/n, x*w/n+1)
			var sum float64
			for yy := y0; yy < y1; yy++ {
				for xx := x0; xx < x1; xx++ {
					p := img.Pix[yy*img.Stride+4*xx:]
					sum += 0.299*float64(p[0]) + 0.587*float64(p[1]) + 0.114*float64(p[2])
				}
			}
			g[y][x] = sum / float64((y1-y0)*(x1-x0))
		}
	}
	var cs [8][n]float64
	for u := range cs {
		for x := 0; x < n; x++ {
			cs[u][x] = math.Cos(float64(2*x+1) * float64(u) * math.Pi / (2 * n))
		}
	}
	var coef [64]float64
	for v := 0; v < 8; v++ {
		for u := 0; u < 8; u++ {
			var sum float64
			for y := 0; y < n; y++ {
				for x := 0; x < n; x++ {
					sum += g[y][x] * cs[u][x] * cs[v][y]
				}
			}
			coef[v*8+u] = sum
		}
	}
	ac := slices.Clone(coef[1:])
	slices.Sort(ac)
	median := ac[len(ac)/2]
	var hash uint64
	for i, c := range coef {
		if c > median {
			hash |= 1 << i
		}
	}
	return hash
}

// Distance is the number of differing bits between two perceptual hashes.
func Distance(a, b uint64) int { return bits.OnesCount64(a ^ b) }

// FormatHash and ParseHash store a perceptual hash as 16 hex digits.
func FormatHash(h uint64) string { return fmt.Sprintf("%016x", h) }

func ParseHash(s string) (uint64, bool) {
	if len(s) != 16 {
		return 0, false
	}
	var h uint64
	if _, err := fmt.Sscanf(s, "%016x", &h); err != nil {
		return 0, false
	}
	return h, true
}
