package runtime

// NewFakeAssembler lets the external runtime_test package use the fake context
// ports of this package's tests.
var NewFakeAssembler = newFakeAssembler
