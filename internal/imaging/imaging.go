// Package imaging turns one uploaded image into the set of smaller ones a page
// should actually download.
//
// It is pure: bytes in, bytes out, no storage and no database. That is what
// makes the expensive part of this service testable without any of the rest of
// it, and what keeps the worker that calls it down to bookkeeping.
package imaging

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// The output formats, and why there are two.
//
// JPEG for photographs, because a picture somebody saves off a page should
// open in whatever they open it with. WebP is roughly a quarter smaller and
// the difference is real, but it is a file that a good number of tools still
// refuse, and a page's images are things people take away.
//
// PNG for anything with transparency, because JPEG has none: flattening a
// render onto white is a visible wrong answer on a page with a dark mode, and
// guessing the background is worse than the bytes.
const (
	JPEGContentType = "image/jpeg"
	JPEGExtension   = ".jpg"
	PNGContentType  = "image/png"
	PNGExtension    = ".png"
)

// ErrUnsupported means the bytes are not an image this package can read.
var ErrUnsupported = errors.New("imaging: unsupported image")

// ErrTooLarge means the image is readable but bigger than Options allows, so
// it was never decoded. Like ErrUnsupported, asking again cannot change it.
var ErrTooLarge = errors.New("imaging: image too large")

// Rendition is one derived image.
type Rendition struct {
	// Name is how the ladder refers to this rung, e.g. "w640".
	Name        string
	Width       int
	Height      int
	ContentType string
	Extension   string
	Bytes       []byte
}

// Options controls what a ladder contains.
type Options struct {
	// Widths to produce. A width at or above the original's is skipped:
	// upscaling invents detail and costs bytes to do it.
	Widths []int
	// Quality is the JPEG quality, 1-100. It does not apply to renditions kept
	// as PNG, which are lossless.
	Quality int
	// MaxPixels and MaxSide bound what is decoded at all. They are checked
	// against the header, before a single pixel is read, because decoding is
	// where an image's size turns into memory: a picture's header costs
	// nothing to read, and its pixels can cost more than the machine has.
	// Zero means DefaultMaxPixels and DefaultMaxSide.
	MaxPixels int
	MaxSide   int
}

// DefaultWidths covers a phone through a retina desktop. The largest is well
// under what a camera produces, because the full-size original is always
// available under its own URL for anyone who actually wants it.
var DefaultWidths = []int{320, 640, 1024, 1600, 2048}

// DefaultQuality is where JPEG stops being visibly lossy for photographs.
const DefaultQuality = 82

// DefaultMaxPixels admits what a phone camera produces at full resolution --
// 50 megapixels is common -- with room to spare, and refuses the rest.
// DefaultMaxSide refuses a picture far longer than anything a page shows
// whole: a long screenshot of a web page, say, which can be modest in pixels
// and still a poor thing to shrink rung by rung.
const (
	DefaultMaxPixels = 64_000_000
	DefaultMaxSide   = 20_000
)

// Supported reports whether a content type is worth handing to Ladder.
func Supported(contentType string) bool {
	switch contentType {
	case "image/jpeg", "image/jpg", "image/png", "image/webp":
		return true
	default:
		// GIF decodes, but only its first frame, which would silently turn an
		// animation into a still. Better to leave it alone.
		return false
	}
}

// Publishable reports whether an image of this content type has a copy that
// can be published in place of the bytes that were uploaded -- one this
// package can strip the camera's own notes out of, byte for byte.
func Publishable(contentType string) bool {
	switch contentType {
	case "image/jpeg", "image/jpg", "image/png":
		return true
	default:
		// A WebP or a GIF is left as it was uploaded: nothing that arrives
		// here comes off a camera in one. See Full.
		return false
	}
}

// Ladder decodes src once and returns a rendition per usable width, smallest
// first. An image smaller than every width produces nothing, which is not an
// error -- it means the original is already the right size.
func Ladder(src []byte, opts Options) ([]Rendition, error) {
	if len(opts.Widths) == 0 {
		opts.Widths = DefaultWidths
	}
	if opts.Quality <= 0 || opts.Quality > 100 {
		opts.Quality = DefaultQuality
	}

	decoded, turn, err := decode(src, opts)
	if err != nil {
		return nil, err
	}
	original, _ := uprightBounds(decoded, turn)

	var ladder []Rendition
	for _, width := range opts.Widths {
		if width >= original {
			continue
		}
		rendition, err := render(decoded, turn, width, opts.Quality)
		if err != nil {
			return nil, err
		}
		ladder = append(ladder, rendition)
	}
	return ladder, nil
}

// Still encodes one image under a given name, shrinking it to at most width.
// Unlike Ladder it always produces something: it is for a single derived image
// -- a video's poster frame -- where "the original is already the right size"
// means encode it as it is, not skip it.
func Still(src []byte, name string, width, quality int) (Rendition, error) {
	if quality <= 0 || quality > 100 {
		quality = DefaultQuality
	}

	decoded, turn, err := decode(src, Options{})
	if err != nil {
		return Rendition{}, err
	}
	if original, _ := uprightBounds(decoded, turn); width <= 0 || width > original {
		width = original
	}

	rendition, err := render(decoded, turn, width, quality)
	if err != nil {
		return Rendition{}, err
	}
	rendition.Name = name
	return rendition, nil
}

// decode returns src's pixels as they are stored, and the EXIF orientation
// that says which way up they are meant to be looked at.
//
// The header is read first and the size checked against opts, so an image
// too large to hold is refused for the cost of reading its first few hundred
// bytes rather than discovered by the process that tried to hold it.
func decode(src []byte, opts Options) (image.Image, int, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if config.Width < 1 || config.Height < 1 {
		return nil, 0, fmt.Errorf("%w: zero-sized image", ErrUnsupported)
	}
	if err := fits(config.Width, config.Height, opts); err != nil {
		return nil, 0, err
	}

	decoded, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	// A phone stores the sensor's own frame and an EXIF tag saying which way
	// up it was held; the standard library's decoders ignore the tag entirely.
	// render applies it to every rung, so each comes out upright and nothing
	// downstream has to know the tag exists.
	return decoded, orientation(src), nil
}

// fits refuses an image larger than opts allows.
func fits(width, height int, opts Options) error {
	maxPixels, maxSide := opts.MaxPixels, opts.MaxSide
	if maxPixels <= 0 {
		maxPixels = DefaultMaxPixels
	}
	if maxSide <= 0 {
		maxSide = DefaultMaxSide
	}
	if width*height <= maxPixels && width <= maxSide && height <= maxSide {
		return nil
	}
	return fmt.Errorf("%w: %dx%d px is %.1f megapixels; the limit is %.1f megapixels and %d px a side",
		ErrTooLarge, width, height, float64(width*height)/1e6, float64(maxPixels)/1e6, maxSide)
}

// uprightBounds is the size of decoded as it is looked at, once turn is
// applied.
func uprightBounds(decoded image.Image, turn int) (width, height int) {
	bounds := decoded.Bounds()
	if swapsAxes(turn) {
		return bounds.Dy(), bounds.Dx()
	}
	return bounds.Dx(), bounds.Dy()
}

// render resizes to width and encodes, preserving the aspect ratio, turning
// the result the way turn says, and choosing the format by whether the pixels
// need one.
func render(decoded image.Image, turn, width, quality int) (Rendition, error) {
	originalWidth, originalHeight := uprightBounds(decoded, turn)
	height := originalHeight * width / originalWidth
	if height < 1 {
		height = 1
	}

	// Resized as stored and turned afterwards. The two commute -- the kernel
	// is symmetric -- and turning means copying, which costs a rung's worth
	// of memory rather than a whole original's.
	stored := image.Rect(0, 0, width, height)
	if swapsAxes(turn) {
		stored = image.Rect(0, 0, height, width)
	}
	resized := image.NewRGBA(stored)
	resize(resized, decoded, scratchBudget)
	upright := orient(resized, turn)

	rendition := Rendition{
		Name:        fmt.Sprintf("w%d", width),
		Width:       width,
		Height:      height,
		ContentType: JPEGContentType,
		Extension:   JPEGExtension,
	}

	var out bytes.Buffer
	if transparent(decoded) {
		rendition.ContentType, rendition.Extension = PNGContentType, PNGExtension
		if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, upright); err != nil {
			return Rendition{}, fmt.Errorf("imaging: encode w%d: %w", width, err)
		}
	} else if err := jpeg.Encode(&out, upright, &jpeg.Options{Quality: quality}); err != nil {
		return Rendition{}, fmt.Errorf("imaging: encode w%d: %w", width, err)
	}

	rendition.Bytes = out.Bytes()
	return rendition, nil
}

// scratchBudget is the most scratch memory one resize may take beyond the
// image it writes into. See resize.
const scratchBudget = 32 << 20

// resize fills dst with src, scaled to fit it exactly.
//
// CatmullRom because these are photographs being shrunk a long way, where a
// cheaper filter shows it. Src rather than Over: this is a resample into an
// empty buffer, and compositing over transparent black darkens the edge of
// anything that has an alpha channel.
//
// The scaler makes two passes -- along each row, then down each column --
// through a buffer of 32 bytes for every destination column of every source
// row. For a small photograph that is tens of megabytes; for a tall image it
// is gigabytes. A 1922x34913 screenshot of a slide deck wanted 1.8 GB for its
// 1600 px rung alone, and took the machine it ran on down with it.
//
// So past budget the two passes are made separately, each in strips: along
// rows a band of rows at a time, then down columns a band of columns at a
// time. A pass along one axis leaves the other exactly alone -- at a scale of
// one the kernel falls on the pixel's own centre with a weight of one -- so no
// strip needs anything from its neighbours, and the result is the one-shot
// result rounded once more in between. What that costs is an intermediate the
// width of dst and the height of src, four bytes a pixel: an eighth of the
// buffer it replaces, and the strips' own buffers never more than budget.
func resize(dst *image.RGBA, src image.Image, budget int) {
	sb, db := src.Bounds(), dst.Bounds()
	sh, dw := sb.Dy(), db.Dx()
	if scratch(dw, sh) <= budget {
		draw.CatmullRom.Scale(dst, db, src, sb, draw.Src, nil)
		return
	}

	// Along rows: src (sw x sh) into mid (dw x sh).
	mid := image.NewRGBA(image.Rect(0, 0, dw, sh))
	rows := max(budget/scratch(dw, 1), 1)
	for y := 0; y < sh; y += rows {
		end := min(y+rows, sh)
		draw.CatmullRom.Scale(mid, image.Rect(0, y, dw, end),
			src, image.Rect(sb.Min.X, sb.Min.Y+y, sb.Max.X, sb.Min.Y+end), draw.Src, nil)
	}

	// Down columns: mid (dw x sh) into dst (dw x dh).
	columns := max(budget/scratch(1, sh), 1)
	for x := 0; x < dw; x += columns {
		end := min(x+columns, dw)
		draw.CatmullRom.Scale(dst, image.Rect(db.Min.X+x, db.Min.Y, db.Min.X+end, db.Max.Y),
			mid, image.Rect(x, 0, end, sh), draw.Src, nil)
	}
}

// scratch is what the scaler's own buffer costs to take source rows to
// destination columns: four float64 channels a cell.
func scratch(columns, rows int) int {
	return 32 * columns * rows
}

// transparent reports whether any pixel is not fully opaque.
//
// It asks the pixels rather than the format: a PNG saved with an alpha channel
// it never uses is the common case, and there is no reason to keep that one as
// a PNG. Opaque() answers immediately for image types that cannot have alpha
// at all, so this costs nothing for a JPEG.
func transparent(img image.Image) bool {
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return !o.Opaque()
	}
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
				return true
			}
		}
	}
	return false
}
