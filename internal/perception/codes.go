// Package perception reads what can be read from a picture by program, and the
// fixed fields a model answers with about it. It knows nothing of the model
// client, the runtime or the session.
package perception

import (
	"context"
	"image"
	"log/slog"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/oned"
	"github.com/makiuchi-d/gozxing/qrcode"
)

// Code is one barcode or QR code read by a program: evidence class
// sensor_observed. [F1224-578]
type Code struct {
	Format string `json:"format"`
	Value  string `json:"value"`
}

// formatNames are the formats taken, by their wire name. EAN-8 and UPC-E are
// left out on purpose: they are so short that they are read out of other codes,
// and a made-up number is worse than none. [F1224-578]
var formatNames = map[gozxing.BarcodeFormat]string{
	gozxing.BarcodeFormat_QR_CODE:  "qr_code",
	gozxing.BarcodeFormat_EAN_13:   "ean_13",
	gozxing.BarcodeFormat_UPC_A:    "upc_a",
	gozxing.BarcodeFormat_CODE_128: "code_128",
	gozxing.BarcodeFormat_CODE_39:  "code_39",
}

// readTimeout bounds one Read, the wait for the slot included. [F1224-579]
const readTimeout = 2 * time.Second

// Decoder reads the codes of pictures, one picture at a time. The library
// cannot be cancelled, so a read that outlives its time keeps the only slot
// until it ends: at worst one goroutine is stuck, and later pictures get no
// codes. [F1224-579]
type Decoder struct {
	slot    chan struct{}
	timeout time.Duration
	scan    func(image.Image) []Code // replaced in tests
}

// NewDecoder returns a Decoder.
func NewDecoder() *Decoder {
	return &Decoder{slot: make(chan struct{}, 1), timeout: readTimeout, scan: scan}
}

// Read returns the codes of img, at most one QR code and one linear code. It
// never fails: what cannot be read in time, or at all, is not there.
// [F1224-578] [F1224-579]
func (d *Decoder) Read(ctx context.Context, img image.Image) []Code {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	select {
	case d.slot <- struct{}{}:
	case <-ctx.Done():
		slog.Warn("perception: gave up waiting for the barcode reader", "elapsed", time.Since(start))
		return nil
	}

	done := make(chan []Code, 1)
	read := d.scan
	go func() {
		var codes []Code
		defer func() {
			// The panic value can hold what was read: it is never logged.
			if recover() != nil {
				slog.Warn("perception: barcode reader panicked", "elapsed", time.Since(start))
			}
			<-d.slot
			done <- codes
		}()
		codes = read(img)
	}()
	select {
	case codes := <-done:
		return codes
	case <-ctx.Done():
		slog.Warn("perception: gave up on the barcode reader", "elapsed", time.Since(start))
		return nil
	}
}

// scan reads img. The order of the linear readers matters: the first that
// reads ends the pass. [F1224-578]
func scan(img image.Image) []Code {
	// The luminance plane of a JPEG is already the gray picture.
	if y, ok := img.(*image.YCbCr); ok {
		img = &image.Gray{Pix: y.Y, Stride: y.YStride, Rect: y.Rect}
	}
	bitmap, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return nil
	}
	hints := map[gozxing.DecodeHintType]interface{}{gozxing.DecodeHintType_TRY_HARDER: true}
	// The value MUST be []gozxing.BarcodeFormat: the reader silently ignores
	// any other type and then reads EAN-8 too.
	eanHints := map[gozxing.DecodeHintType]interface{}{
		gozxing.DecodeHintType_TRY_HARDER: true,
		gozxing.DecodeHintType_POSSIBLE_FORMATS: []gozxing.BarcodeFormat{
			gozxing.BarcodeFormat_EAN_13, gozxing.BarcodeFormat_UPC_A,
		},
	}

	var codes []Code
	take := func(r gozxing.Reader, h map[gozxing.DecodeHintType]interface{}) bool {
		res, err := r.Decode(bitmap, h)
		if err != nil {
			return false
		}
		name, ok := formatNames[res.GetBarcodeFormat()]
		if !ok {
			return false
		}
		codes = append(codes, Code{Format: name, Value: res.GetText()})
		return true
	}
	take(qrcode.NewQRCodeReader(), hints)
	_ = take(oned.NewCode128Reader(), hints) ||
		take(oned.NewCode39Reader(), hints) ||
		take(oned.NewMultiFormatUPCEANReader(eanHints), eanHints)
	return codes
}
