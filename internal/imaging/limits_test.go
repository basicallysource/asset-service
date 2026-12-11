package imaging

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

// headerOnlyJPEG is the front of a JPEG and nothing else: the markers that
// say how big it is, and no pixels. It is how a test can hand over an image
// far too large to hold without anybody holding it -- and since there is
// nothing to decode, an error other than ErrTooLarge means something tried.
func headerOnlyJPEG(width, height int) []byte {
	return []byte{
		0xFF, 0xD8, // SOI
		0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, // APP0, JFIF
		0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00,
		0xFF, 0xC0, 0x00, 0x11, 0x08, // SOF0, 8 bits a sample
		byte(height >> 8), byte(height), byte(width >> 8), byte(width),
		0x03, // three components: Y, then Cb and Cr at half resolution
		0x01, 0x22, 0x00, 0x02, 0x11, 0x01, 0x03, 0x11, 0x01,
	}
}

// The picture that prompted this: a slide deck exported as one long page.
func TestAnImageTooLargeIsRefusedFromItsHeader(t *testing.T) {
	src := headerOnlyJPEG(1922, 34913)
	if config, _, err := image.DecodeConfig(bytes.NewReader(src)); err != nil || config.Width != 1922 || config.Height != 34913 {
		t.Fatalf("the fixture does not read as a 1922x34913 JPEG: %+v, %v", config, err)
	}

	_, err := Ladder(src, Options{})
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if _, err := Still(src, "poster", 320, 0); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Still: err = %v, want ErrTooLarge", err)
	}
}

func TestTheLimitsAreThePixelCountAndTheLongestSide(t *testing.T) {
	for _, c := range []struct {
		name          string
		width, height int
		opts          Options
		refused       bool
	}{
		{"a 50 megapixel phone photograph", 8160, 6144, Options{}, false},
		{"over the default pixel count", 9000, 8000, Options{}, true},
		{"a long page under the default side", 2378, 16384, Options{}, false},
		{"a long page over the default side", 1922, 34913, Options{}, true},
		{"a wide panorama over the default side", 28800, 900, Options{}, true},
		{"over a pixel count of the caller's", 1200, 900, Options{MaxPixels: 1_000_000}, true},
		{"over a side of the caller's", 1200, 900, Options{MaxSide: 1000}, true},
		{"within the caller's", 1200, 900, Options{MaxPixels: 1_080_000, MaxSide: 1200}, false},
	} {
		err := fits(c.width, c.height, c.opts)
		if refused := errors.Is(err, ErrTooLarge); refused != c.refused {
			t.Errorf("%s (%dx%d): err = %v, want refused = %v", c.name, c.width, c.height, err, c.refused)
		}
	}
}

// A real image over a limit is refused the same way, before it is decoded.
func TestALadderHonoursTheCallersLimit(t *testing.T) {
	_, err := Ladder(testImage(t, 1200, 900), Options{Widths: []int{320}, MaxPixels: 500_000})
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

// Resizing in strips is the same resize, made in pieces small enough to hold:
// the result has to match the one-shot one to within the rounding of the
// intermediate, whatever the strips' size and wherever their edges fall.
func TestResizingInStripsMatchesResizingInOneGo(t *testing.T) {
	// A JPEG, so the source is what decoding a photograph gives: YCbCr with
	// its colour at half resolution, which strip edges on odd rows have to
	// address correctly.
	const width, height = 61, 403
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.Set(x, y, color.RGBA{
				R: uint8(255 * x / width), G: uint8(255 * y / height),
				B: uint8((x*7 + y*3) % 256 / 4 * 2), A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	src, err := jpeg.Decode(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := src.(*image.YCbCr); !ok {
		t.Fatalf("decoded %T, want *image.YCbCr", src)
	}

	for _, size := range []image.Rectangle{
		image.Rect(0, 0, 23, 151), // shrunk both ways, by a ratio that is not whole
		image.Rect(0, 0, 61, 97),  // shrunk down the columns alone
		image.Rect(0, 0, 9, 403),  // shrunk along the rows alone
	} {
		whole := image.NewRGBA(size)
		resize(whole, src, 1<<62)

		for _, budget := range []int{scratch(size.Dx(), 7), scratch(size.Dx(), 1), 1} {
			strips := image.NewRGBA(size)
			resize(strips, src, budget)

			worst := 0
			for i := range whole.Pix {
				worst = max(worst, abs(int(whole.Pix[i])-int(strips.Pix[i])))
			}
			if worst > 2 {
				t.Errorf("%v with a budget of %d bytes differs from the one-shot resize by up to %d levels", size.Max, budget, worst)
			}
		}
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
