package knowledge

import (
	"errors"
	"fmt"
)

// ErrNotFound is returned when a requested knowledge item does not exist.
var ErrNotFound = errors.New("knowledge: not found")

// ErrDuplicate is returned when AddItem detects content that is already saved
// (by URL exact match or by vector cosine similarity >= dedup threshold).
type ErrDuplicate struct {
	ExistingTitle string
	Similarity    float64
}

// Error is the text that reaches logs and wrapped errors, so it carries the
// existing item's title length only. [F1213-59] The owner-facing text that
// names the item is UserMessage.
func (e ErrDuplicate) Error() string {
	return fmt.Sprintf("similar content already saved (title_len=%d, %.0f%% match)", len(e.ExistingTitle), e.Similarity*100)
}

// UserMessage is the response text for the owner who tried to save the item:
// it names their own existing item. Never log it. [F1213-59]
func (e ErrDuplicate) UserMessage() string {
	return fmt.Sprintf("similar content already saved: %q (%.0f%% match)", e.ExistingTitle, e.Similarity*100)
}
