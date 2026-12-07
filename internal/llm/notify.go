package llm

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// HealthEventKind names a provider-health transition worth telling a human.
type HealthEventKind string

const (
	// EventSustained: consecutive failures crossed sustainedFailureThreshold.
	EventSustained HealthEventKind = "sustained"
	// EventRecovered: a provider that had escalated succeeded again.
	EventRecovered HealthEventKind = "recovered"
	// EventFailureRate: the failure rate over the recent window crossed the
	// alert threshold (intermittent failure that never reaches "sustained").
	EventFailureRate HealthEventKind = "failure_rate"
	// EventModelNotListed: the startup probe found the configured model id
	// missing from the vendor's model list.
	EventModelNotListed HealthEventKind = "model_not_listed"
)

// HealthEvent is one transition. It carries classified labels only: Reason is
// a short label such as "http_404", never a provider error body.
type HealthEvent struct {
	Kind                HealthEventKind
	Provider, Model     string
	Reason              string
	ConsecutiveFailures int
	FailurePct          int
	Window              int
}

// Notifier receives health events. Implementations MUST NOT assume they run
// on the request path: the chain calls Notify from its own goroutine.
type Notifier interface {
	Notify(ctx context.Context, ev HealthEvent) error
}

// MessageSender is the narrow slice of a chat client the notifier needs;
// *discord.Client satisfies it.
type MessageSender interface {
	Send(ctx context.Context, message string) error
}

type senderNotifier struct{ s MessageSender }

// NewSenderNotifier returns a Notifier that posts one message per sustained,
// failure-rate or model-not-listed event. Recovery events are not pushed.
// Messages never include a provider error body.
func NewSenderNotifier(s MessageSender) Notifier {
	if s == nil {
		return nil
	}
	// [F1203-52] the Discord channel: *discord.Client is the MessageSender.
	return &senderNotifier{s: s}
}

func (n *senderNotifier) Notify(ctx context.Context, ev HealthEvent) error {
	var msg string
	switch ev.Kind {
	case EventSustained:
		msg = fmt.Sprintf("[LLM alert] provider %s (model %s) has failed %d times in a row; last reason: %s",
			ev.Provider, ev.Model, ev.ConsecutiveFailures, ev.Reason)
	case EventFailureRate:
		msg = fmt.Sprintf("[LLM alert] provider %s (model %s) failure rate is %d%% over the last %d calls; last reason: %s",
			ev.Provider, ev.Model, ev.FailurePct, ev.Window, ev.Reason)
	case EventModelNotListed:
		msg = fmt.Sprintf("[LLM alert] provider %s: configured model %s is not in the vendor's model list (%s); "+
			"set a listed model id in the provider's *_MODEL env var",
			ev.Provider, ev.Model, ev.Reason)
	case EventRecovered:
		return nil
	default:
		return nil
	}
	// [F1203-52]
	if err := n.s.Send(ctx, msg); err != nil {
		return fmt.Errorf("llm: send health alert: %w", err)
	}
	return nil
}

// SetNotifier installs (or, with nil, removes) the health-event sink. It is
// safe to call while the chain is serving traffic.
func (c *Chain) SetNotifier(n Notifier) {
	if n == nil {
		c.notifier.Store(nil)
		return
	}
	c.notifier.Store(&n)
}

// notifyTimeout bounds one notification send.
const notifyTimeout = 10 * time.Second

// dispatch sends events to the notifier, each from its own goroutine with its
// own timeout, detached from ctx's cancellation (context.WithoutCancel), so a slow
// or failing sink never delays or alters the result of CompleteJSON and a
// finished request does not cancel an alert. Callers MUST NOT hold the health
// tracker lock.
func (c *Chain) dispatch(ctx context.Context, events []HealthEvent) {
	if len(events) == 0 {
		return
	}
	np := c.notifier.Load()
	if np == nil {
		return
	}
	n := *np
	for _, ev := range events {
		// [F1203-51]
		go func(ev HealthEvent) {
			sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyTimeout)
			defer cancel()
			if err := n.Notify(sendCtx, ev); err != nil {
				slog.Warn("llm: health notification failed",
					"kind", string(ev.Kind), "provider", ev.Provider, "error", err)
			}
		}(ev)
	}
}
