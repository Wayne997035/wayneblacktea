package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

const (
	// personaBodyLimit caps the PUT body; six short fields fit many times over.
	personaBodyLimit = 1024
	// personaStoreTimeout bounds each store call of the two routes.
	personaStoreTimeout = 5 * time.Second
)

// The constant error messages: no answer repeats anything the caller sent.
const (
	msgPersonaBody      = "invalid request body"
	msgPersonaTooLarge  = "request body too large"
	msgPersonaField     = "unknown field"
	msgPersonaMissing   = "all of directness, humor, verbosity, initiative, challenge_level, context_mode are required"
	msgPersonaRange     = "directness, humor, initiative and challenge_level must be numbers between 0 and 1"
	msgPersonaVerbosity = "verbosity must be one of minimal, adaptive, detailed"
	msgPersonaMode      = "context_mode must be one of incident, exploration, execution"
	msgPersonaInternal  = "internal server error"
)

// personaJSON is the body of both routes. It is never decoded into: matching of
// struct fields ignores case, so Put compares the keys itself. [F1224-375]
type personaJSON struct {
	Directness     float64 `json:"directness"`
	Humor          float64 `json:"humor"`
	Verbosity      string  `json:"verbosity"`
	Initiative     float64 `json:"initiative"`
	ChallengeLevel float64 `json:"challenge_level"`
	ContextMode    string  `json:"context_mode"`
}

func personaBody(s runtime.PersonaSettings) personaJSON {
	p := s.Profile
	return personaJSON{
		Directness: p.Directness, Humor: p.Humor, Verbosity: p.Verbosity,
		Initiative: p.Initiative, ChallengeLevel: p.ChallengeLevel, ContextMode: string(s.Mode),
	}
}

// PersonaHandler serves GET and PUT /api/control/persona. [F1224-375]
type PersonaHandler struct {
	store runtime.PersonaStore
}

// NewPersonaHandler serves store.
func NewPersonaHandler(store runtime.PersonaStore) *PersonaHandler {
	return &PersonaHandler{store: store}
}

// Get returns the stored settings, the defaults when nothing is stored.
// [F1224-375]
func (h *PersonaHandler) Get(c echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), personaStoreTimeout)
	defer cancel()
	s, err := h.store.GetPersona(ctx)
	if err != nil {
		slog.Warn("persona: read failed", "error", err)
		return c.JSON(http.StatusInternalServerError, errResp(msgPersonaInternal))
	}
	return c.JSON(http.StatusOK, personaBody(s))
}

// Put replaces the stored settings with exactly the six fields of the body and
// answers with what it wrote. Nothing is written on any error. [F1224-375]
func (h *PersonaHandler) Put(c echo.Context) error {
	s, status, msg := decodePersona(c)
	if status != http.StatusOK {
		return c.JSON(status, errResp(msg))
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), personaStoreTimeout)
	defer cancel()
	if err := h.store.UpsertPersona(ctx, s); err != nil {
		slog.Warn("persona: write failed", "error", err)
		return c.JSON(http.StatusInternalServerError, errResp(msgPersonaInternal))
	}
	return c.JSON(http.StatusOK, personaBody(s))
}

// readPersonaObject reads one JSON object of at most personaBodyLimit bytes
// with nothing after it.
func readPersonaObject(c echo.Context) (map[string]json.RawMessage, int, string) {
	dec := json.NewDecoder(http.MaxBytesReader(c.Response(), c.Request().Body, personaBodyLimit))
	var obj map[string]json.RawMessage
	err := dec.Decode(&obj)
	if err == nil {
		// Only the end of the body may follow the object.
		if _, terr := dec.Token(); !errors.Is(terr, io.EOF) {
			err = errors.Join(errors.New("trailing data"), terr)
		}
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, http.StatusRequestEntityTooLarge, msgPersonaTooLarge
	case err != nil || obj == nil: // obj is nil for a body of null
		return nil, http.StatusBadRequest, msgPersonaBody
	}
	return obj, http.StatusOK, ""
}

// decodePersona returns the settings of the request, or the status and message
// that refuse it. Keys are compared as written. [F1224-375]
func decodePersona(c echo.Context) (runtime.PersonaSettings, int, string) {
	var none runtime.PersonaSettings
	obj, status, msg := readPersonaObject(c)
	if status != http.StatusOK {
		return none, status, msg
	}
	var in personaJSON
	fields := map[string]any{
		"directness": &in.Directness, "humor": &in.Humor, "verbosity": &in.Verbosity,
		"initiative": &in.Initiative, "challenge_level": &in.ChallengeLevel, "context_mode": &in.ContextMode,
	}
	for key := range obj {
		if _, ok := fields[key]; !ok {
			return none, http.StatusBadRequest, msgPersonaField
		}
	}
	for key := range fields {
		if raw, ok := obj[key]; !ok || string(raw) == "null" {
			return none, http.StatusBadRequest, msgPersonaMissing
		}
	}
	for key, dst := range fields {
		if err := json.Unmarshal(obj[key], dst); err != nil {
			return none, http.StatusBadRequest, msgPersonaBody
		}
	}
	s := runtime.PersonaSettings{
		Profile: runtime.InteractionProfile{
			Directness: in.Directness, Humor: in.Humor, Verbosity: in.Verbosity,
			Initiative: in.Initiative, ChallengeLevel: in.ChallengeLevel,
		},
		Mode: runtime.ContextMode(in.ContextMode),
	}
	if msg := refusePersona(s); msg != "" {
		return none, http.StatusBadRequest, msg
	}
	return s, http.StatusOK, ""
}

// refusePersona says which part of s Validate refuses, "" when none. Each part
// is checked against otherwise default settings, so the allowed values are
// written down in one place only.
func refusePersona(s runtime.PersonaSettings) string {
	numbers := runtime.DefaultPersonaSettings()
	numbers.Profile = s.Profile
	numbers.Profile.Verbosity = runtime.VerbosityAdaptive
	verbosity := runtime.DefaultPersonaSettings()
	verbosity.Profile.Verbosity = s.Profile.Verbosity
	switch {
	case numbers.Validate() != nil:
		return msgPersonaRange
	case verbosity.Validate() != nil:
		return msgPersonaVerbosity
	case s.Validate() != nil:
		return msgPersonaMode
	}
	return ""
}
