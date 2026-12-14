// Package loglint holds a repo-wide static guard (test-only) that keeps
// task, decision, goal and concept titles out of log lines and error text
// [F1213-48]. See title_log_scan_test.go for the rules and what they cannot
// see.
package loglint
