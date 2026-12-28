package presence

// Pictures attached to a message. A picture is uploaded over HTTP, kept in
// memory only and named by an id that a user.text refers to. Nothing here
// writes to disk or to a table, and nothing logs a picture or its id.

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"mime"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	echomw "github.com/labstack/echo/v4/middleware"
	"golang.org/x/time/rate"

	"github.com/Wayne997035/wayneblacktea/v3/internal/perception"
	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

const (
	// maxImageBytes is this route's own cap, independent of the global body
	// limit.
	maxImageBytes = 1_000_000
	// maxImageSide is the longest side accepted, in pixels.
	maxImageSide = 1568
	// maxScans is far above the ten or so of an ordinary progressive JPEG.
	maxScans = 100
	// jpegQuality is high because the browser already compressed once and text
	// must stay readable.
	jpegQuality = 95
	// mediaTypeJPEG is the only media type taken and held.
	mediaTypeJPEG = "image/jpeg"
	// maxStoreBytes is what all held pictures may add up to.
	maxStoreBytes = 32 << 20
	// defaultImageTTL is how long an unused picture is kept.
	defaultImageTTL = 30 * time.Minute
	// dailyImageLimit is how many questions and re-answers may carry a picture
	// in one day.
	dailyImageLimit = 100
)

// taipeiZone is where the day of the limit starts; no daylight saving, so a
// fixed offset is exact.
var taipeiZone = time.FixedZone(today.Timezone, 8*60*60)

// The codes of a refused upload or of a message with a picture.
const (
	errCodeInvalidRequest   = "invalid_request"
	errCodeImageTooLarge    = "image_too_large"
	errCodeUnsupportedImage = "unsupported_image"
	errCodeImageUnavailable = "image_unavailable"
	errCodeImageExpired     = "image_expired"
	errCodeImageDailyLimit  = "image_daily_limit"
)

// imageStore holds the uploaded pictures of this process. A picture goes ttl
// after it was last used, and all of them together stay within maxStoreBytes,
// the least recently used going first. [F1224-532]
//
// It also counts the pictures handed out per Taipei day and stops at
// dailyImageLimit. The count is in memory, so a restart zeroes it: it stops a
// runaway, the bill is in the cost ledger. [F1224-534]
type imageStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	entries map[uuid.UUID]*imageEntry
	total   int    // bytes held
	uses    uint64 // orders the entries by last use
	day     string // the Taipei date count belongs to
	count   int    // pictures handed out on day

	reader *perception.Decoder // reads the codes of an upload [F1224-580]
}

type imageEntry struct {
	data    []byte // never changed after put
	codes   []perception.Code
	expires time.Time
	used    uint64
	timer   *time.Timer
}

// newImageStore returns an empty store; ttl <= 0 means defaultImageTTL.
func newImageStore(ttl time.Duration) *imageStore {
	if ttl <= 0 {
		ttl = defaultImageTTL
	}
	return &imageStore{
		ttl: ttl, now: time.Now, entries: make(map[uuid.UUID]*imageEntry), reader: perception.NewDecoder(),
	}
}

// put keeps data, which the caller must not change afterwards, and returns its
// new id.
func (s *imageStore) put(data []byte) uuid.UUID {
	return s.putRead(data, nil)
}

// putRead is put for a picture whose codes were read. [F1224-580]
func (s *imageStore) putRead(data []byte, codes []perception.Code) uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.total+len(data) > maxStoreBytes && len(s.entries) > 0 {
		s.dropLocked(s.leastUsedLocked())
	}
	id := uuid.New()
	e := &imageEntry{data: data, codes: codes}
	s.entries[id] = e
	s.total += len(data)
	s.useLocked(e)
	e.timer = time.AfterFunc(s.ttl, func() { s.expire(id) })
	return id
}

// take hands out the picture of id and keeps it for another ttl. A non-empty
// code is why it cannot be had; nothing changes then. The bytes stay valid
// after the store drops the picture.
func (s *imageStore) take(id uuid.UUID) ([]byte, string) {
	data, _, code := s.takeRead(id)
	return data, code
}

// takeRead is take that also hands out the codes of the picture. [F1224-580]
func (s *imageStore) takeRead(id uuid.UUID) ([]byte, []perception.Code, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[id]
	if !ok || !s.now().Before(e.expires) {
		return nil, nil, errCodeImageExpired
	}
	if day := s.now().In(taipeiZone).Format(time.DateOnly); day != s.day {
		s.day, s.count = day, 0
	}
	if s.count >= dailyImageLimit {
		return nil, nil, errCodeImageDailyLimit
	}
	s.count++
	s.useLocked(e)
	return e.data, e.codes, ""
}

func (s *imageStore) useLocked(e *imageEntry) {
	s.uses++
	e.used, e.expires = s.uses, s.now().Add(s.ttl)
}

// expire runs on the timer of id. The expiry is compared again under the lock:
// a use after the timer was set puts it off.
func (s *imageStore) expire(id uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[id]
	if !ok {
		return
	}
	if left := e.expires.Sub(s.now()); left > 0 {
		e.timer.Reset(left)
		return
	}
	s.dropLocked(id)
}

func (s *imageStore) leastUsedLocked() uuid.UUID {
	var oldest uuid.UUID
	least := uint64(math.MaxUint64)
	for id, e := range s.entries {
		if e.used < least {
			oldest, least = id, e.used
		}
	}
	return oldest
}

func (s *imageStore) dropLocked(id uuid.UUID) {
	if e, ok := s.entries[id]; ok {
		e.timer.Stop()
		s.total -= len(e.data)
		delete(s.entries, id)
	}
}

// registerImageRoutes mounts the picture routes on g, so both need the group's
// credential. Only the upload is limited: one per second per IP, burst 5.
// [F1224-530]
func (h *handler) registerImageRoutes(g *echo.Group) {
	limit := echomw.RateLimiter(echomw.NewRateLimiterMemoryStoreWithConfig(
		echomw.RateLimiterMemoryStoreConfig{Rate: rate.Limit(1), Burst: 5}))
	g.GET("/presence/images", h.imageStatus)
	g.POST("/presence/images", h.uploadImage, limit)
}

// pictures is the store a message may take its picture from, nil when no
// model reads pictures.
func (h *handler) pictures() *imageStore {
	if !h.cfg.Images {
		return nil
	}
	return h.images
}

// imageStatus answers GET /presence/images. [F1224-530]
func (h *handler) imageStatus(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]bool{"enabled": h.cfg.Images})
}

// uploadImage answers POST /presence/images. The body is the raw JPEG.
// [F1224-530]
func (h *handler) uploadImage(c echo.Context) error {
	if !h.cfg.Images {
		return failImage(c, http.StatusServiceUnavailable, errCodeImageUnavailable)
	}
	mediaType, _, err := mime.ParseMediaType(c.Request().Header.Get("Content-Type"))
	if err != nil || mediaType != mediaTypeJPEG {
		return failImage(c, http.StatusUnsupportedMediaType, errCodeUnsupportedImage)
	}
	data, err := io.ReadAll(http.MaxBytesReader(c.Response().Writer, c.Request().Body, maxImageBytes))
	if err != nil {
		// The second case is the global BodyLimit, which trips while reading
		// a body without a Content-Length.
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) || errors.Is(err, echo.ErrStatusRequestEntityTooLarge) {
			return failImage(c, http.StatusRequestEntityTooLarge, errCodeImageTooLarge)
		}
		return failImage(c, http.StatusBadRequest, errCodeInvalidRequest)
	}
	if len(data) == 0 {
		return failImage(c, http.StatusBadRequest, errCodeInvalidRequest)
	}
	// The codes are read from the picture as uploaded; finding none, or running
	// out of time, is not a failed upload. [F1224-580]
	var codes []perception.Code
	clean, err := reencodeJPEG(data, func(img image.Image) {
		codes = h.images.reader.Read(c.Request().Context(), img)
	})
	switch {
	case errors.Is(err, errImageDimensions):
		return failImage(c, http.StatusRequestEntityTooLarge, errCodeImageTooLarge)
	case err != nil:
		return failImage(c, http.StatusUnsupportedMediaType, errCodeUnsupportedImage)
	}
	return c.JSON(http.StatusCreated, map[string]string{"image_id": h.images.putRead(clean, codes).String()})
}

var (
	errImageDimensions = errors.New("presence: image dimensions over the limit")
	errImageScans      = errors.New("presence: too many scans in the image")
)

// reencodeJPEG checks data is a JPEG within maxImageSide and returns it encoded
// again, which drops position data, the orientation tag and anything appended
// to the file. The size is read from the header BEFORE the full decode, which
// is what allocates the pixels. Only image/jpeg is used: image.Decode would
// accept whatever other formats some package registered. [F1224-531]
func reencodeJPEG(data []byte, look func(image.Image)) ([]byte, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("presence: read image header: %w", err)
	}
	if cfg.Width > maxImageSide || cfg.Height > maxImageSide {
		return nil, errImageDimensions
	}
	// Every scan of a progressive JPEG walks the whole picture, however little it
	// holds, and the decoder cannot be stopped. FF DA never occurs in pixel data,
	// where FF is followed by 00. [F1224-785]
	if bytes.Count(data, []byte{0xff, 0xda}) > maxScans {
		return nil, errImageScans
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("presence: decode image: %w", err)
	}
	look(img)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, fmt.Errorf("presence: encode image: %w", err)
	}
	return out.Bytes(), nil
}

func failImage(c echo.Context, status int, code string) error {
	return c.JSON(status, map[string]string{"error": code})
}
