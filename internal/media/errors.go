package media

import "errors"

// Errors that say why a file was refused. The messages are shown to the owner,
// so they never contain file names or content.
var (
	// ErrUnsupported: the content is not a JPEG, PNG or WebP image that this app can store.
	ErrUnsupported = errors.New("not a JPEG, PNG or WebP image")
	// ErrAnimated: an animated PNG or WebP.
	ErrAnimated = errors.New("animated images are not supported")
	// ErrCorrupt: the file is damaged or cut short, or lies about its size.
	ErrCorrupt = errors.New("the image is damaged or incomplete")
	// ErrTooBig: more pixels or memory than the server accepts.
	ErrTooBig = errors.New("the image is too large to process safely")
	// ErrMissing: the stored file is not there.
	ErrMissing = errors.New("the photo file is missing")
	// ErrDamaged: the stored file failed its checks (tampered, truncated or swapped).
	ErrDamaged = errors.New("the photo file is damaged or has been changed")
)
