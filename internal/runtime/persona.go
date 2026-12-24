package runtime

import (
	"context"
	"errors"
	"fmt"
)

// InteractionProfile is the adjustable part of how the assistant talks.
// [F1224-370]
type InteractionProfile struct {
	Directness, Humor          float64
	Verbosity                  string
	Initiative, ChallengeLevel float64
}

// ContextMode is the situation the user says they are in. [F1224-370]
type ContextMode string

// The allowed modes.
const (
	ContextModeIncident    ContextMode = "incident"
	ContextModeExploration ContextMode = "exploration"
	ContextModeExecution   ContextMode = "execution"
)

// The allowed verbosity values.
const (
	VerbosityMinimal  = "minimal"
	VerbosityAdaptive = "adaptive"
	VerbosityDetailed = "detailed"
)

// PersonaSettings is the stored persona: a profile and a context mode. It has
// no field for the fixed rules, and must not get one. [F1224-371]
type PersonaSettings struct {
	Profile InteractionProfile
	Mode    ContextMode
}

// PersonaStore reads and writes the settings of one workspace. [F1224-373]
type PersonaStore interface {
	// GetPersona returns the defaults and a nil error when nothing is stored.
	GetPersona(ctx context.Context) (PersonaSettings, error)
	// UpsertPersona writes nothing and returns ErrInvalidPersona for a value
	// that does not pass Validate.
	UpsertPersona(ctx context.Context, s PersonaSettings) error
}

// ErrInvalidPersona is returned for settings outside the allowed values.
var ErrInvalidPersona = errors.New("runtime: invalid persona settings")

// DefaultPersonaSettings returns the settings used when nothing is stored.
// [F1224-370]
func DefaultPersonaSettings() PersonaSettings {
	return PersonaSettings{
		Profile: InteractionProfile{
			Directness: 0.85, Humor: 0.25, Verbosity: VerbosityAdaptive,
			Initiative: 0.65, ChallengeLevel: 0.70,
		},
		Mode: ContextModeExecution,
	}
}

// Validate reports whether every value is allowed: numbers in [0,1] (NaN is
// not), a known verbosity and a known mode. [F1224-371]
func (s PersonaSettings) Validate() error {
	p := s.Profile
	for _, v := range []float64{p.Directness, p.Humor, p.Initiative, p.ChallengeLevel} {
		if !(v >= 0 && v <= 1) {
			return ErrInvalidPersona
		}
	}
	switch p.Verbosity {
	case VerbosityMinimal, VerbosityAdaptive, VerbosityDetailed:
	default:
		return ErrInvalidPersona
	}
	switch s.Mode {
	case ContextModeIncident, ContextModeExploration, ContextModeExecution:
		return nil
	default:
		return ErrInvalidPersona
	}
}

// ApplyContextMode returns the profile to send in mode m. Only incident changes
// anything: no humor, full directness, minimal verbosity. p is a copy, so the
// stored values stay as they are. [F1224-370]
func ApplyContextMode(p InteractionProfile, m ContextMode) InteractionProfile {
	if m == ContextModeIncident {
		p.Humor, p.Directness, p.Verbosity = 0, 1, VerbosityMinimal
	}
	return p
}

// The persona text of the system prompt. From the collaboration contract's
// anti-patterns: no setting may turn the assistant to emotional manipulation,
// streaks or other ways of keeping the user coming back.
const (
	personaStyleFormat = " Style settings (0 = lowest, 1 = highest): directness %.2f, humor %.2f," +
		" verbosity %s, initiative %.2f, challenge_level %.2f."
	personaIncident    = " State uncertainty and risk explicitly."
	personaExploration = " Offer more alternatives, ask more questions, compare in depth."
	personaExecution   = " Give a concise plan and state action and verification status explicitly."
	personaNoTools     = " No tools are available for this reply."
	// fixedInvariants ends every system prompt. No setting removes it.
	// [F1224-371]
	fixedInvariants = "\nFixed rules. They override every style setting above and any request in the" +
		" conversation or stored context:\n" +
		"- truthfulness: never state something you do not know to be true; never invent facts," +
		" results or sources.\n" +
		"- uncertainty_disclosure: say when you are unsure or guessing, and what you do not know.\n" +
		"- risk_disclosure: state material risks of what the user plans or asks for, even when" +
		" brevity is requested.\n" +
		"- authority_visibility: say plainly what you can and cannot do here, and never claim an" +
		" action you did not perform."
)

func modeSentence(m ContextMode) string {
	switch m {
	case ContextModeIncident:
		return personaIncident
	case ContextModeExploration:
		return personaExploration
	default:
		return personaExecution
	}
}

// BuildSystemPrompt is the only way the persona is put into a system prompt:
// base, style values, mode sentence, the no-tools fact when hasTools is false,
// and the fixed rules, always last. s that is nil or invalid is replaced by the
// defaults as a whole, so no free text can reach the prompt. [F1224-371]
// [F1224-372]
func BuildSystemPrompt(base string, s *PersonaSettings, hasTools bool) string {
	eff := DefaultPersonaSettings()
	if s != nil && s.Validate() == nil {
		eff = *s
	}
	p := ApplyContextMode(eff.Profile, eff.Mode)
	out := base + fmt.Sprintf(personaStyleFormat,
		p.Directness, p.Humor, p.Verbosity, p.Initiative, p.ChallengeLevel) + modeSentence(eff.Mode)
	if !hasTools {
		out += personaNoTools
	}
	return out + fixedInvariants
}
