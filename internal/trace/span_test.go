package trace_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/trace"
	"github.com/google/uuid"
)

// fakeKey is assembled at run time so no literal key sits in the source.
func fakeKey() string { return "sk-" + strings.Repeat("a", 24) }

// fakeURL is a fake connection string with password as its password.
func fakeURL(password string) string { return "postgres://u:" + password + "@h" }

// splitKey is a fake token holding part, with a zero width space in its prefix.
func splitKey(part string) string { return "gh\u200bp_" + strings.Repeat("a", 36-len(part)) + part }

func openSQLiteTraceStore(t *testing.T) *sqlite.TraceStore {
	t.Helper()
	d, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "trace.db"), "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return sqlite.NewTraceStore(d)
}

func newSpan(runID uuid.UUID, seq int) trace.Span {
	// Sub-millisecond digits prove both stores truncate the same way.
	at := time.Date(2026, 12, 1, 10, 0, seq, 123456789, time.UTC)
	return trace.Span{
		ID: uuid.New(), RunID: runID, Type: trace.SpanModelCall, Sequence: seq,
		StartedAt: at, FinishedAt: at.Add(time.Second),
	}
}

// metaStrings lists every text value of a span that Prepare covers.
func metaStrings(s trace.Span) []string {
	m := s.Metadata
	return []string{
		s.Summary, m.Status, m.TriggerType, m.TriggerRef, m.PrincipalKind,
		m.Provider, m.Model, m.FinishReason, m.ErrorCode, m.Capability,
	}
}

// insertAndList writes spans without calling Prepare first and reads them back.
func insertAndList(t *testing.T, store *sqlite.TraceStore, runID uuid.UUID, spans []trace.Span) []trace.Span {
	t.Helper()
	ctx := context.Background()
	if err := store.InsertSpans(ctx, spans); err != nil {
		t.Fatalf("InsertSpans: %v", err)
	}
	got, err := store.ListByRunID(ctx, runID)
	if err != nil {
		t.Fatalf("ListByRunID: %v", err)
	}
	if len(got) != len(spans) {
		t.Fatalf("read %d spans, want %d", len(got), len(spans))
	}
	return got
}

// [F1223-40] A credential crossing the clip point is redacted before the clip,
// and NUL / invalid UTF-8 never reach the database.
func TestTraceStore_PrepareBeforeClip(t *testing.T) {
	runID := uuid.New()
	straddle := newSpan(runID, 0)
	straddle.Summary = strings.Repeat("x", 190) + fakeKey()
	straddle.Metadata.TriggerRef = strings.Repeat("x", 190) + fakeKey()
	dirty := newSpan(runID, 1)
	dirty.Summary = "a\x00b\xffc"
	dirty.Metadata.Model = "m\x00\xfe"
	long := newSpan(runID, 2)
	long.Summary = strings.Repeat("界", 500)

	got := insertAndList(t, openSQLiteTraceStore(t), runID, []trace.Span{straddle, dirty, long})

	for _, s := range got {
		for _, v := range metaStrings(s) {
			if strings.Contains(v, "sk-a") {
				t.Errorf("span %d keeps a key fragment: %q", s.Sequence, v)
			}
			if n := utf8.RuneCountInString(v); n > 201 {
				t.Errorf("span %d field has %d runes, want at most 201", s.Sequence, n)
			}
			if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
				t.Errorf("span %d field is not clean text: %q", s.Sequence, v)
			}
		}
	}
	if got[1].Summary != "abc" || got[1].Metadata.Model != "m" {
		t.Errorf("cleaned values = %q / %q, want abc / m", got[1].Summary, got[1].Metadata.Model)
	}
}

// [F1223-40] [F1223-46] No marker of the registry reaches the database as
// written, in the summary or in any metadata string.
func TestTraceStore_NeutralizesEveryMarker(t *testing.T) {
	store := openSQLiteTraceStore(t)
	markers := safetext.BoundaryMarkers()
	if len(markers) == 0 {
		t.Fatal("no boundary markers to test")
	}
	for i, marker := range markers {
		runID := uuid.New()
		s := newSpan(runID, i)
		s.Summary = "ref=" + marker
		s.Metadata = trace.Metadata{
			Status: marker, TriggerType: marker, TriggerRef: marker, PrincipalKind: marker,
			Provider: marker, Model: marker, FinishReason: marker, ErrorCode: marker,
			Capability: marker, // [F1224-231]
		}
		got := insertAndList(t, store, runID, []trace.Span{s})
		for f, v := range metaStrings(got[0]) {
			if strings.Contains(v, marker) {
				t.Errorf("marker %d survived in field %d: %q", i, f, v)
			}
		}
	}
}

// [F1223-40] Prepare hands back a copy; the caller's spans are not rewritten.
func TestPrepare_ReturnsCopy(t *testing.T) {
	in := []trace.Span{{Summary: fakeKey(), Metadata: trace.Metadata{Model: fakeKey()}}}
	orig := slices.Clone(in)
	out := trace.Prepare(in)
	if in[0] != orig[0] {
		t.Errorf("input was modified: %+v", in[0])
	}
	if strings.Contains(out[0].Summary, fakeKey()) || strings.Contains(out[0].Metadata.Model, fakeKey()) {
		t.Errorf("copy is not redacted: %+v", out[0])
	}
}

// [F1223-40] [F1223-46]
func TestDigestText(t *testing.T) {
	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return "sha256:" + hex.EncodeToString(h[:])
	}
	cases := []struct{ name, in, want string }{
		{"empty stays empty", "", ""},
		{"plain text", "hello", sum("hello")},
		{"credential is redacted before hashing", "k " + fakeKey(), sum("k [REDACTED:openai-key]")},
		{"NUL and bad UTF-8 are dropped before hashing", "a\x00b\xff", sum("ab")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := trace.DigestText(tc.in); got != tc.want {
				t.Errorf("DigestText = %q, want %q", got, tc.want)
			}
		})
	}
}

// rawSpan is a span whose Type and digests were never prepared: raw text, a
// value that only looks like a digest, and a credential as the type.
func rawSpan(runID uuid.UUID, seq int) trace.Span {
	s := newSpan(runID, seq)
	s.Type = trace.SpanType(fakeKey())
	s.InputDigest = "raw words " + fakeKey()
	s.OutputDigest = "sha256:" + fakeKey()
	return s
}

// [F1223-71] InsertSpans never stores text handed to it as a digest or a type.
func TestTraceStore_RawDigestAndTypeNeverStored(t *testing.T) {
	runID := uuid.New()
	raw := rawSpan(runID, 0)
	valid := newSpan(runID, 1)
	valid.InputDigest = trace.DigestText("objective")

	got := insertAndList(t, openSQLiteTraceStore(t), runID, []trace.Span{raw, valid})

	if got[0].InputDigest != trace.DigestText(raw.InputDigest) {
		t.Errorf("InputDigest = %q, want the digest of the given text", got[0].InputDigest)
	}
	if got[0].OutputDigest != trace.DigestText(raw.OutputDigest) {
		t.Errorf("OutputDigest = %q, want the digest of the given text", got[0].OutputDigest)
	}
	for _, v := range []string{got[0].InputDigest, got[0].OutputDigest, string(got[0].Type)} {
		if strings.Contains(v, "raw words") || strings.Contains(v, fakeKey()) {
			t.Errorf("raw text was stored: %q", v)
		}
	}
	if got[1].InputDigest != valid.InputDigest || got[1].OutputDigest != "" || got[1].Type != valid.Type {
		t.Errorf("valid values changed: %+v", got[1])
	}
}

// [F1223-74] A credential is not hidden by what separates it from its keyword:
// an invisible character or a non-ASCII space.
func TestTraceStore_HiddenSeparatorsDoNotHideKeys(t *testing.T) {
	const secret = "abcdefgh12345678"
	rows := []struct{ name, in string }{
		{"zero width space", "Bearer\u200b" + secret},
		{"lower case keyword", "bearer\u2060" + secret},
		{"keyword split too", "Be\u200barer\u200b" + secret},
		{"beside a plain key", fakeKey() + " Bearer\u200b" + secret},
		{"key that ends in the keyword", "sk-\u200b" + strings.Repeat("a", 24) + "bearer\u200b" + secret},
		{"braille blank", "Bearer\u2800" + secret},
		{"braille blank in the key", "Bearer " + secret[:3] + "\u2800" + secret},
		{"null notehead", "Bearer\U0001D159" + secret},
		{"no-break space", "Bearer\u00a0" + secret},
		{"ideographic space", "Bearer\u3000" + secret},
		{"vertical tab", "Bearer\v" + secret},
		{"no-break space before equals", "password\u00a0= " + secret},
		// [F1223-76] Two credentials joined by an invisible character: the first
		// match also eats the start of the second one.
		{"two split keys joined", splitKey("Zz9") + "\u200b" + splitKey(secret)},
		{"two urls joined", fakeURL("Zz9") + "\u200b" + fakeURL(secret)},
		// [F1223-86] NUL and bad UTF-8 separate credentials too.
		{"two keys, NUL between", ghp("Zz9") + "\x00" + ghp(secret)},
		{"two keys, bad UTF-8 between", ghp("Zz9") + "\xff" + ghp(secret)},
		{"NUL after the keyword", "Bearer\x00" + secret},
		{"bad UTF-8 after the keyword", "Bearer\xff" + secret},
		// [F1223-88] One character splits "://", another hides the password.
		{"NUL inside a url", ":/\x00/u:" + secret + "\u00a0x@h"},
		{"bad UTF-8 inside a url", ":\xff//u:" + secret + "\u3000x@h"},
		{"zero width space inside a url", ":\u200b//u:" + secret + "\u00a0x@h"},
		{"NUL as the user of a url", "redis://\x00:" + secret + "@h"},
		{"bad UTF-8 as the host of a url", "redis://u:" + secret + "@\xff/db"},
		{"NUL inside a url, invisible user", ":\x00//\u200b:" + secret + "@h"},
		{"NUL inside a url, invisible host", ":\x00//u:" + secret + "@\u200b/db"},
		// [F1224-01] The host is hidden as well.
		{"zero width space inside a url and as its host", ":\u200b//u:" + secret + "@\u200b/db"},
		{"NUL inside a url and as its host", ":\x00//u:" + secret + "@\x00/db"},
		// [F1224-02] Spaces that may not show, or hardly.
		{"vertical tab inside a url", "redis:/\v/:" + secret + "@h"},
		{"line separator inside a url", "redis:/\u2028/:" + secret + "@h"},
		{"hair space inside a url", "redis:/\u200a/:" + secret + "@h"},
		// A value that starts with "[" is seen by one look only.
		{"bracket value, as written", "password=\x00[" + secret},
		{"bracket value, split keyword", "pass\u200bword=\u3000[" + secret},
		{"bracket value, NUL in the keyword", "pass\x00word=\u200b[" + secret},
		{"noncharacter in the key", "ghp_" + strings.Repeat("a", 20) + "\ufdd0" + strings.Repeat("a", 10) + secret},
	}
	store := openSQLiteTraceStore(t)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			runID := uuid.New()
			s := newSpan(runID, 0)
			s.Summary, s.Metadata.Model = tc.in, tc.in
			got := insertAndList(t, store, runID, []trace.Span{s})[0]
			for field, v := range map[string]string{"summary": got.Summary, "model": got.Metadata.Model} {
				if strings.Contains(v, secret) || !strings.Contains(v, "[REDACTED:") {
					t.Errorf("%s = %q, want the credential redacted", field, v)
				}
			}
		})
	}
}

// [F1223-75] Text without a credential is kept as it is, so its digest is the
// one runtime_turns holds for the same output.
func TestSanitize_KeepsTextWithoutCredentials(t *testing.T) {
	for name, text := range map[string]string{
		"ideographic space":   "\u4eca\u5929\u3000\u5929\u6c23\u5f88\u597d",
		"no-break space":      "10\u00a0kg",
		"joined emoji":        "\U0001F468\u200d\U0001F469\u200d\U0001F467 ok",
		"variation selector":  "\u2764\ufe0f",
		"spaces around a url": "see\u3000https://example.com/a:b\u3000me@example.com",
	} {
		t.Run(name, func(t *testing.T) {
			if got := trace.Sanitize(text); got != text {
				t.Errorf("Sanitize = %q, want %q", got, text)
			}
			sum := sha256.Sum256([]byte(text))
			if got, want := trace.DigestText(text), "sha256:"+hex.EncodeToString(sum[:]); got != want {
				t.Errorf("DigestText = %q, want %q", got, want)
			}
		})
	}
}

// [F1223-72] A character that renders as nothing does not hide a credential.
func TestTraceStore_InvisibleRunesDoNotHideKeys(t *testing.T) {
	// invisible is removed from the value read back before looking for gone;
	// has must be present; a non-empty same must be read back unchanged.
	type row struct{ name, in, invisible, has, gone, same string }
	const marker = "[REDACTED:"
	key := fakeKey()
	var rows []row
	for name, r := range map[string]string{
		"zero width space": "\u200b", "soft hyphen": "\u00ad", "byte order mark": "\ufeff",
		"word joiner": "\u2060", "control": "\u0001", "variation selector": "\ufe0f",
		"grapheme joiner": "\u034f",
	} {
		rows = append(rows, row{name: name, in: key[:10] + r + key[10:], invisible: r, has: marker, gone: key})
	}
	spaced := "a\tb\nc\fd\re"
	rows = append(rows,
		row{name: "whitespace is kept", in: spaced, same: spaced},
		row{name: "CR separates", in: "Bearer\rabcdefgh12345678", has: "[REDACTED:bearer]"},
		row{name: "FF separates", in: "Bearer\fabcdefgh12345678", has: "[REDACTED:bearer]"},
		row{name: "invisible user name", in: "redis://" + "\u200b" + ":hunter2pw@cache.example", gone: "hunter2pw"},
		row{name: "tail after openai key", in: "sk-" + strings.Repeat("a", 24) + "\u200b" + "TAILSECRET", gone: "TAILSECRET"},
		row{name: "tail after stripe key", in: "sk_live_abc" + "\u200b" + "TAILSECRET", gone: "TAILSECRET"},
		row{name: "tail after bearer", in: "Bearer abcd" + "\u200b" + "TAILSECRET", gone: "TAILSECRET"},
	)

	store := openSQLiteTraceStore(t)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			runID := uuid.New()
			s := newSpan(runID, 0)
			s.Summary, s.Metadata.Model = tc.in, tc.in
			got := insertAndList(t, store, runID, []trace.Span{s})[0]
			for field, v := range map[string]string{"summary": got.Summary, "model": got.Metadata.Model} {
				if tc.has != "" && !strings.Contains(v, tc.has) {
					t.Errorf("%s = %q, want it to contain %q", field, v, tc.has)
				}
				if tc.invisible != "" {
					v = strings.ReplaceAll(v, tc.invisible, "")
				}
				if tc.gone != "" && strings.Contains(v, tc.gone) {
					t.Errorf("%s = %q still holds %q", field, v, tc.gone)
				}
				if tc.same != "" && v != tc.same {
					t.Errorf("%s = %q, want %q", field, v, tc.same)
				}
			}
		})
	}
}

// ghp is a fake token long enough to match, ending in tail.
func ghp(tail string) string { return "gh" + "p_" + strings.Repeat("a", 30) + tail }

// [F1223-85] A boundary marker split by characters that do not show is not
// stored: the whole value is replaced.
func TestSanitize_SplitBoundaryMarkerIsReplaced(t *testing.T) {
	spaced := 0
	for _, m := range safetext.BoundaryMarkers() {
		r := []rune(m)
		half := len(r) / 2
		inputs := []string{
			string(r[:half]) + "\u200b" + string(r[half:]),
			string(r[:half]) + "\ufe0f" + string(r[half:]),
		}
		if strings.Contains(m, " ") {
			spaced++
			inputs = append(inputs, strings.Replace(m, " ", "\u00a0", 1))
		}
		for _, in := range inputs {
			if got := trace.Sanitize("ref=" + in); got != "[REDACTED:unsafe-text]" {
				t.Errorf("Sanitize(%q) = %q", in, got)
			}
		}
	}
	if spaced == 0 {
		t.Fatal("no marker with a space")
	}
}
