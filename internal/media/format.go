// Package media handles photos: it recognises the formats this app stores,
// strips metadata without re-encoding, makes thumbnails, and keeps the files on
// disk, encrypted when the journal is.
package media

import (
	"bytes"
	"fmt"
)

// The only formats that are stored.
const (
	MimeJPEG = "image/jpeg"
	MimePNG  = "image/png"
	MimeWebP = "image/webp"
)

// AllowedFormats is how the formats are named to the owner.
const AllowedFormats = "JPEG, PNG or WebP"

// Limits on what is accepted, checked from the file's header before anything is decoded.
const (
	MaxPixels = 64_000_000 // 8000 x 8000; a 40 MP photo is 7296 x 5472
	MaxSide   = 20_000
)

// Sniff names the format from the first bytes. The file name and the type the
// browser claimed play no part.
func Sniff(b []byte) (string, error) {
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return MimeJPEG, nil
	case bytes.HasPrefix(b, pngSig):
		return MimePNG, nil
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return MimeWebP, nil
	}
	return "", ErrUnsupported
}

// cleaned is a photo with its metadata removed: the same compressed pixel data
// in a new wrapper.
type cleaned struct {
	mime        string
	data        []byte
	w, h        int // as stored
	orientation int // 1 to 8
	meta        exifInfo
	icc         []byte // the colour profile, to carry over to the thumbnails
	trailing    int    // bytes dropped after the end of the image
	decodeBytes int64  // upper bound for what decoding will allocate
}

func clean(b []byte) (*cleaned, error) {
	mime, err := Sniff(b)
	if err != nil {
		return nil, err
	}
	var c *cleaned
	switch mime {
	case MimeJPEG:
		c, err = cleanJPEG(b)
	case MimePNG:
		c, err = cleanPNG(b)
	default:
		c, err = cleanWebP(b)
	}
	if err != nil {
		return nil, err
	}
	c.mime = mime
	if c.w < 1 || c.h < 1 || c.w > MaxSide || c.h > MaxSide || int64(c.w)*int64(c.h) > MaxPixels {
		return nil, fmt.Errorf("%w (%d x %d pixels)", ErrTooBig, c.w, c.h)
	}
	return c, nil
}

// displayed is the size the photo has when shown upright.
func (c *cleaned) displayed() (w, h int) {
	if c.orientation >= 5 {
		return c.h, c.w
	}
	return c.w, c.h
}
