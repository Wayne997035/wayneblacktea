package llm

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
)

// probeOutcome is the three-way result of the startup model-list probe.
type probeOutcome int

const (
	// probeInconclusive: the probe could not tell (401/403/429/5xx, network
	// error, unparseable body). It must NEVER be read as "model missing".
	probeInconclusive probeOutcome = iota
	// probeListed: the vendor listed the configured model id.
	probeListed
	// probeNotListed: the vendor answered 200 and the id is not in the list.
	probeNotListed
)

type probeResult struct {
	outcome probeOutcome
	status  int
}

// probeModel asks the vendor's model list whether c.model still exists. The
// URL is derived from c.endpoint so there is no second endpoint literal; the
// caller's ctx supplies the deadline. It logs only the status code and a
// redacted transport error, never the Authorization header.
func (c *GroqClient) probeModel(ctx context.Context) probeResult {
	url := strings.TrimSuffix(c.endpoint, "/chat/completions") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		slog.Warn("llm: groq model probe inconclusive", "provider", c.Name(), "error", sanitiseTransportErr(err))
		return probeResult{outcome: probeInconclusive}
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		slog.Warn("llm: groq model probe inconclusive", "provider", c.Name(), "error", sanitiseTransportErr(err))
		return probeResult{outcome: probeInconclusive}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		slog.Warn("llm: groq model probe inconclusive", "provider", c.Name(), "status", resp.StatusCode)
		return probeResult{outcome: probeInconclusive, status: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, groqMaxBody))
	if err != nil {
		slog.Warn("llm: groq model probe inconclusive", "provider", c.Name(), "status", resp.StatusCode, "error", sanitiseTransportErr(err))
		return probeResult{outcome: probeInconclusive, status: resp.StatusCode}
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		slog.Warn("llm: groq model probe inconclusive", "provider", c.Name(), "status", resp.StatusCode, "reason", "unparseable_body")
		return probeResult{outcome: probeInconclusive, status: resp.StatusCode}
	}
	// [F1203-53] 200 + parseable list: the verdict is whether the id is in it.
	for _, m := range parsed.Data {
		if m.ID == c.model {
			slog.Info("llm: groq model is listed by the vendor", "provider", c.Name(), "model", c.model)
			return probeResult{outcome: probeListed, status: resp.StatusCode}
		}
	}
	return probeResult{outcome: probeNotListed, status: resp.StatusCode}
}

// ProbeGroqModels checks every Groq provider in the chain against the vendor's
// model list. A configured model that is missing logs ERROR and publishes
// EventModelNotListed; every other outcome is log-only. Chains without a Groq
// provider return immediately without any request.
func (c *Chain) ProbeGroqModels(ctx context.Context) {
	for _, p := range c.providers {
		g, ok := p.(*GroqClient)
		if !ok {
			continue
		}
		if g.probeModel(ctx).outcome != probeNotListed {
			continue
		}
		slog.Error(
			"llm: configured groq model is not in the vendor model list",
			"provider", g.Name(),
			"model", g.Model(),
			"reason", reasonModelNotListed,
			"hint", "set GROQ_MODEL to an id the vendor lists",
		)
		c.dispatch(ctx, []HealthEvent{{
			Kind: EventModelNotListed, Provider: g.Name(), Model: g.Model(), Reason: reasonModelNotListed,
		}})
	}
}

const reasonModelNotListed = "model_not_listed"
