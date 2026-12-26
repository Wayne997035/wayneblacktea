package presence

// Pictures attached to a message. A picture is uploaded over HTTP, kept in
// memory only and named by an id that a user.text refers to. Nothing here
// writes to disk or to a table, and nothing logs a picture or its id.

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"sync"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	echomw "github.com/labstack/echo/v4/middleware"
	"golang.org/x/time/rate"
)

// maxImageBytes is this route's own cap, independent of the global body limit.
const maxImageBytes = 1_000_000

// The codes of a refused upload or of a message with a picture.
const (
	errCodeInvalidRequest   = "invalid_request"
	errCodeImageTooLarge    = "image_too_large"
	errCodeUnsupportedImage = "unsupported_image"
	errCodeImageUnavailable = "image_unavailable"
)

// imageStore holds the uploaded pictures of this process.
type imageStore struct {
	mu      sync.Mutex
	entries map[uuid.UUID][]byte
}

func newImageStore() *imageStore {
	return &imageStore{entries: make(map[uuid.UUID][]byte)}
}

func (s *imageStore) put(data []byte) uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := uuid.New()
	s.entries[id] = data
	return id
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
	if err != nil || mediaType != "image/jpeg" {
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
	return c.JSON(http.StatusCreated, map[string]string{"image_id": h.images.put(data).String()})
}

func failImage(c echo.Context, status int, code string) error {
	return c.JSON(status, map[string]string{"error": code})
}
