package presence

import (
	"time"

	"golang.org/x/time/rate"
)

// How many messages reach a model: all sessions together may send
// messageBurst at once and messagesPerMinute over time. Every one of them is
// billed. [F1224-660]
const (
	messagesPerMinute = 12
	messageBurst      = 6

	errCodeRateLimited = "rate_limited"
)

// messageLimit is the one budget of messages of a RegisterRoutes call. It is
// held by the handler, never by a Session: a reconnect must not refill it.
// It starts full. [F1224-660]
type messageLimit struct {
	limiter *rate.Limiter
	now     func() time.Time
}

// newMessageLimit returns a full budget read on the clock now.
func newMessageLimit(now func() time.Time) *messageLimit {
	return &messageLimit{
		limiter: rate.NewLimiter(rate.Every(time.Minute/messagesPerMinute), messageBurst),
		now:     now,
	}
}

// allow takes one message from the budget and reports whether there was one.
func (l *messageLimit) allow() bool { return l.limiter.AllowN(l.now(), 1) }
