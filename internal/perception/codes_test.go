package perception

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"slices"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/oned"
	"github.com/makiuchi-d/gozxing/qrcode"
)

// barcode draws one code with the library's own writer.
func barcode(t *testing.T, format gozxing.BarcodeFormat, content string) image.Image {
	t.Helper()
	var w gozxing.Writer
	width, height := 500, 200
	var hints map[gozxing.EncodeHintType]interface{}
	switch format {
	case gozxing.BarcodeFormat_QR_CODE:
		w, width, height = qrcode.NewQRCodeWriter(), 400, 400
		hints = map[gozxing.EncodeHintType]interface{}{gozxing.EncodeHintType_CHARACTER_SET: "UTF-8"}
	case gozxing.BarcodeFormat_CODE_128:
		w = oned.NewCode128Writer()
	case gozxing.BarcodeFormat_CODE_39:
		w = oned.NewCode39Writer()
	case gozxing.BarcodeFormat_EAN_13:
		w = oned.NewEAN13Writer()
	case gozxing.BarcodeFormat_UPC_A:
		w = oned.NewUPCAWriter()
	case gozxing.BarcodeFormat_EAN_8:
		w = oned.NewEAN8Writer()
	case gozxing.BarcodeFormat_ITF:
		w = oned.NewITFWriter()
	default:
		t.Fatalf("no writer for %s", format)
	}
	img, err := w.Encode(content, format, width, height, hints)
	if err != nil {
		t.Fatalf("draw %s: %v", format, err)
	}
	return img
}

// turned is src rotated a quarter turn.
func turned(src image.Image) image.Image {
	b := src.Bounds()
	out := image.NewGray(image.Rect(0, 0, b.Dy(), b.Dx()))
	for y := range b.Dy() {
		for x := range b.Dx() {
			out.Set(b.Dy()-1-y, x, src.At(x, y))
		}
	}
	return out
}

// photo pastes the codes left to right onto a white 1200x900 picture and takes
// it through JPEG, as an upload would be.
func photo(t *testing.T, canvas draw.Image, codes ...image.Image) image.Image {
	t.Helper()
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	x := 50
	for _, c := range codes {
		b := c.Bounds()
		draw.Draw(canvas, image.Rect(x, 100, x+b.Dx(), 100+b.Dy()), c, b.Min, draw.Src)
		x += b.Dx() + 80
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	img, err := jpeg.Decode(&buf)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return img
}

func colourPhoto(t *testing.T, codes ...image.Image) image.Image {
	t.Helper()
	return photo(t, image.NewRGBA(image.Rect(0, 0, 1200, 900)), codes...)
}

func wantCodes(t *testing.T, img image.Image, want ...Code) {
	t.Helper()
	if got := NewDecoder().Read(context.Background(), img); !slices.Equal(got, want) {
		t.Errorf("codes = %+v, want %+v", got, want)
	}
}

// [F1224-578] The five formats, each read exactly.
func TestReadCodes_Formats(t *testing.T) {
	const (
		ean13 = "4710088412348"
		upca  = "036000291452"
	)
	qr := Code{Format: "qr_code", Value: "https://example.test/a?b=1"}
	ean := Code{Format: "ean_13", Value: ean13}
	eanImg := func() image.Image { return barcode(t, gozxing.BarcodeFormat_EAN_13, ean13[:12]) }
	qrImg := func() image.Image { return barcode(t, gozxing.BarcodeFormat_QR_CODE, qr.Value) }

	for name, tc := range map[string]struct {
		img  image.Image
		want []Code
	}{
		"qr":     {colourPhoto(t, qrImg()), []Code{qr}},
		"ean-13": {colourPhoto(t, eanImg()), []Code{ean}},
		"upc-a": {
			colourPhoto(t, barcode(t, gozxing.BarcodeFormat_UPC_A, upca[:11])),
			[]Code{{Format: "upc_a", Value: upca}},
		},
		"code 128": {
			colourPhoto(t, barcode(t, gozxing.BarcodeFormat_CODE_128, "Abc-123456")),
			[]Code{{Format: "code_128", Value: "Abc-123456"}},
		},
		"code 39": {
			colourPhoto(t, barcode(t, gozxing.BarcodeFormat_CODE_39, "ABC-1234")),
			[]Code{{Format: "code_39", Value: "ABC-1234"}},
		},
		"qr and ean-13":   {colourPhoto(t, qrImg(), eanImg()), []Code{qr, ean}},
		"quarter turn":    {colourPhoto(t, turned(eanImg())), []Code{ean}},
		"no code":         {colourPhoto(t), nil},
		"grayscale image": {photo(t, image.NewGray(image.Rect(0, 0, 1200, 900)), eanImg()), []Code{ean}},
	} {
		t.Run(name, func(t *testing.T) { wantCodes(t, tc.img, tc.want...) })
	}
}

// [F1224-578] A short symbology is never read, since it can be made up out of
// another code; only one linear code is reported.
func TestReadCodes_NeverGuessesShortCodes(t *testing.T) {
	t.Run("ean-8", func(t *testing.T) {
		wantCodes(t, colourPhoto(t, barcode(t, gozxing.BarcodeFormat_EAN_8, "9638507")))
	})
	t.Run("itf", func(t *testing.T) {
		wantCodes(t, colourPhoto(t, barcode(t, gozxing.BarcodeFormat_ITF, "12345678901231")))
	})
	// EAN-13 left, Code 39 right: with Code 39 on the left an EAN reader that
	// goes first does not find the EAN either.
	t.Run("code 39 wins over ean-13", func(t *testing.T) {
		img := colourPhoto(t,
			barcode(t, gozxing.BarcodeFormat_EAN_13, "471008841234"),
			barcode(t, gozxing.BarcodeFormat_CODE_39, "ABC-1234"))
		wantCodes(t, img, Code{Format: "code_39", Value: "ABC-1234"})
	})
}
