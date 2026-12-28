package llm

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/aicost"
)

// [F1124-50] Deterministic router over GenerateClient candidates. The nine
// routing dimensions (13_MODEL_RUNTIME.md:49-58) map to RoutingRequest fields.
// Select never reads a clock or a random source: same input, same output.

// ErrNoCandidateSatisfiesRequest is returned when every candidate is filtered
// out by health, capability, sensitivity or cost.
var ErrNoCandidateSatisfiesRequest = errors.New("llm router: no candidate satisfies the request")

// ErrUnknownSensitivity is returned for a Sensitivity label that is neither
// "", "public" nor "private". Unknown labels fail closed. [F1124-51]
var ErrUnknownSensitivity = errors.New("llm router: unknown sensitivity label")

// TaskClass names a kind of work, e.g. "chat", "classify", "deep_reasoning".
type TaskClass string

const (
	sensitivityPublic  = "public"
	sensitivityPrivate = "private"
)

// taskClassPriority is the fixed provider priority per TaskClass, keyed by
// GenerateClient.Name(). Earlier = preferred.
//
//	chat:           groq, claude, openrouter, openai-compatible
//	classify:       groq, openrouter, openai-compatible, claude
//	deep_reasoning: claude, openrouter, openai-compatible, groq
//	conversation:   claude, groq, openrouter, openai-compatible
//
// A candidate absent from a class's list sorts after the listed ones, in
// Candidates slice order. An empty or unknown TaskClass uses Candidates order.
// This table only orders candidates; who can be one is decided by
// runtimeProviders. [F1224-650]
var taskClassPriority = map[TaskClass][]string{
	"chat":           {"groq", "claude", "openrouter", "openai-compatible"},
	"classify":       {"groq", "openrouter", "openai-compatible", "claude"},
	"deep_reasoning": {"claude", "openrouter", "openai-compatible", "groq"},
	// [F1224-240] Claude first: a free Groq account gets 100 requests a day per
	// model, a question that uses a tool costs two or three of them, and the
	// background classifiers share that quota.
	TaskClassConversation: {"claude", "groq", "openrouter", "openai-compatible"},
}

// TaskClassConversation is the class for interactive conversation turns.
// [F1209-13]
const TaskClassConversation TaskClass = "conversation"

// RoutingRequest carries the nine routing dimensions.
type RoutingRequest struct {
	TaskClass TaskClass
	// LatencyTarget is accepted but does not filter yet: no provider reports
	// latency here. 0 = no preference.
	LatencyTarget time.Duration
	// Modality is the required-capability shape: every true bool field must be
	// true on the candidate. MaxContext is ignored here (see ContextSizeTokens).
	Modality            Capabilities
	Sensitivity         string // "", "public", "private"
	RequiresToolCalling bool
	// CostBudgetMicroUSD != 0 keeps only candidates whose rate is known: the
	// model comes from Model() (modelNamer), a candidate without Model() is
	// unknown and excluded, and an OpenRouter "a|b" list is known only when
	// every model in it is. The amount itself is not compared yet. [F1209-14]
	CostBudgetMicroUSD int64
	ContextSizeTokens  int
	PreferredProvider  string // "" = no preference
}

// RouterConfig configures NewRouter.
type RouterConfig struct {
	Candidates []GenerateClient
	// Healthy reports whether a provider (by Name()) may be used. Required.
	Healthy func(provider string) bool
	// PrivateProviders lists provider names allowed for Sensitivity "private".
	// nil/empty rejects all private requests.
	PrivateProviders []string
}

// Router selects one GenerateClient per request.
type Router struct {
	candidates []GenerateClient
	healthy    func(string) bool
	private    map[string]struct{}
}

// NewRouter validates cfg. A nil Healthy or empty Candidates is an error so the
// health dimension can never silently become "everything is healthy".
func NewRouter(cfg RouterConfig) (*Router, error) {
	if cfg.Healthy == nil {
		return nil, errors.New("llm router: Healthy is required")
	}
	if len(cfg.Candidates) == 0 {
		return nil, errors.New("llm router: at least one candidate is required")
	}
	seen := make(map[string]struct{}, len(cfg.Candidates))
	for _, c := range cfg.Candidates {
		if c == nil {
			return nil, errors.New("llm router: nil candidate")
		}
		// [F1224-653] health, exclude and priority all go by name.
		name := c.Name()
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("llm router: duplicate candidate %q", name)
		}
		seen[name] = struct{}{}
	}
	priv := make(map[string]struct{}, len(cfg.PrivateProviders))
	for _, n := range cfg.PrivateProviders {
		priv[n] = struct{}{}
	}
	return &Router{
		candidates: append([]GenerateClient(nil), cfg.Candidates...),
		healthy:    cfg.Healthy,
		private:    priv,
	}, nil
}

// Select picks a candidate. Order: unknown-sensitivity check; then health,
// capability, sensitivity and cost filters; only then PreferredProvider (within
// the surviving set); otherwise the TaskClass priority table.
func (r *Router) Select(req RoutingRequest) (GenerateClient, error) {
	return r.SelectExcluding(req, nil)
}

// SelectExcluding is Select with a set of provider Name()s removed from the
// pool, applied at the same layer as the health filter so PreferredProvider
// cannot bring an excluded provider back. nil exclude filters nothing; when
// every candidate is excluded it returns ErrNoCandidateSatisfiesRequest.
// [F1209-12]
func (r *Router) SelectExcluding(req RoutingRequest, exclude map[string]struct{}) (GenerateClient, error) {
	switch req.Sensitivity {
	case "", sensitivityPublic, sensitivityPrivate:
	default:
		return nil, ErrUnknownSensitivity
	}

	var pool []GenerateClient
	for _, c := range r.candidates {
		if r.admits(c, req, exclude) {
			pool = append(pool, c)
		}
	}
	if len(pool) == 0 {
		return nil, ErrNoCandidateSatisfiesRequest
	}

	if req.PreferredProvider != "" {
		for _, c := range pool {
			if c.Name() == req.PreferredProvider {
				return c, nil
			}
		}
	}

	for _, name := range taskClassPriority[req.TaskClass] {
		for _, c := range pool {
			if c.Name() == name {
				return c, nil
			}
		}
	}
	return pool[0], nil
}

// admits reports whether c survives the exclude, health, capability,
// sensitivity and cost filters.
func (r *Router) admits(c GenerateClient, req RoutingRequest, exclude map[string]struct{}) bool {
	name := c.Name()
	if !r.healthy(name) {
		return false
	}
	if _, skip := exclude[name]; skip {
		return false
	}
	if !satisfies(c.Capabilities(), req) {
		return false
	}
	if req.Sensitivity == sensitivityPrivate {
		if _, ok := r.private[name]; !ok {
			return false
		}
	}
	// fail closed: an unknown rate cannot be held to a budget. [F1209-14]
	return req.CostBudgetMicroUSD == 0 || rateKnown(c)
}

// modalityMet reports whether c has every capability flagged in need.
func modalityMet(c, need Capabilities) bool {
	return (!need.Text || c.Text) && (!need.ImageInput || c.ImageInput) &&
		(!need.AudioInput || c.AudioInput) && (!need.AudioOutput || c.AudioOutput) &&
		(!need.ToolCalling || c.ToolCalling) && (!need.Realtime || c.Realtime)
}

func satisfies(c Capabilities, req RoutingRequest) bool {
	if !modalityMet(c, req.Modality) {
		return false
	}
	if req.RequiresToolCalling && !c.ToolCalling {
		return false
	}
	if req.ContextSizeTokens > 0 && c.MaxContext < req.ContextSizeTokens {
		return false
	}
	return true
}

// rateKnown reports whether every model c may call has a known rate. A
// candidate that does not implement modelNamer, or reports an empty model, is
// unknown. [F1209-14]
func rateKnown(c GenerateClient) bool {
	m, ok := c.(modelNamer)
	if !ok {
		return false
	}
	model := m.Model()
	if model == "" {
		return false
	}
	for _, part := range strings.Split(model, "|") {
		if !aicost.RateKnown(part) {
			return false
		}
	}
	return true
}
