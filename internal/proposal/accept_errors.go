package proposal

// OpError names the operation that failed while an AcceptAdapter materialised
// or prepared a proposal (for example "creating goal"). [F1208-120]
//
// Error() renders "<Op>: <Err>", byte-identical to the former
// fmt.Errorf("creating goal: %w", err) text, so HTTP logs and existing tests
// are unaffected. Unwrap() exposes Err so errors.Is / errors.As still reach the
// underlying sentinel or value-typed error (gtd.ErrConflict, knowledge.ErrDuplicate).
//
// Always construct and return it as a pointer (&OpError{...}): the methods have
// pointer receivers, and a value would not satisfy errors.As(err, &opErr) with
// `var opErr *OpError`.
type OpError struct {
	Op  string
	Err error
}

// Error implements error. A nil Err yields just Op instead of panicking.
func (e *OpError) Error() string {
	if e.Err == nil {
		return e.Op
	}
	return e.Op + ": " + e.Err.Error()
}

// Unwrap returns the wrapped error so errors.Is / errors.As traverse it.
func (e *OpError) Unwrap() error {
	return e.Err
}
