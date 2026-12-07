package llm

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	rK    = "KKKKKKKKKK"
	rAIza = "AIzaSyAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

// redactRow is one row of the v4 "Redaction exact table". secret is the text
// that must be present in the input (positive control) and absent from the
// output; unchanged rows (secret == "") must come out byte-identical.
type redactRow struct {
	id     string
	in     string
	want   string
	secret string
}

// redactSecretRows is R01-R54 (AC 15).
func redactSecretRows() []redactRow {
	return []redactRow{
		{"R01", "bearer sk-or-v1-AAAAAAAAAA", "bearer [REDACTED]", "sk-or-v1-AAAAAAAAAA"},
		{"R02", "BEARER " + rK, "BEARER [REDACTED]", rK},
		{"R03", "Bearer\t" + rK, "Bearer [REDACTED]", rK},
		{"R04", "Bearer\n" + rK, "Bearer [REDACTED]", rK},
		{"R05", "Bearer  " + rK, "Bearer [REDACTED]", rK},
		{"R06", "Authorization: Bearer " + rK, "Authorization: Bearer [REDACTED]", rK},
		{"R07", "Authorization: Basic dXNlcjpwYXNz", "Authorization: Basic [REDACTED]", "dXNlcjpwYXNz"},
		{"R08", "Authorization: Basic  short", "Authorization: Basic  [REDACTED]", "short"},
		{"R09", `Authorization: Digest a="x", b="y"`, `Authorization: [REDACTED] a="x", b="y"`, "Digest"},
		{"R10", "x-api-key:" + rK, "x-api-key:[REDACTED]", rK},
		{"R11", "x-api-key: " + rK, "x-api-key: [REDACTED]", rK},
		{"R12", "X-Api-Key: " + rK, "X-Api-Key: [REDACTED]", rK},
		{"R13", "x-api-key:\nContent-Type: x", "x-api-key:\nContent-Type: x", ""},
		{"R14", "Cookie: sid=" + rK + "; a=b", "Cookie: [REDACTED]", rK},
		{"R15", "Set-Cookie: sid=" + rK + "; Path=/\nX: y", "Set-Cookie: [REDACTED]\nX: y", rK},
		{"R16", "openai-organization: org-" + rK, "openai-organization: [REDACTED]", "org-" + rK},
		{"R17", `{"api_key":"` + rK + `"}`, `{"api_key":"[REDACTED]"}`, rK},
		{"R18", `{"apiKey": "` + rK + `"}`, `{"apiKey": "[REDACTED]"}`, rK},
		{"R19", `{"authorization":"` + rK + `"}`, `{"authorization":"[REDACTED]"}`, rK},
		{"R20", `{"authorization":"Bearer ` + rK + `"}`, `{"authorization":"[REDACTED]"}`, rK},
		{"R21", `{"auth_token":"` + rK + `"}`, `{"auth_token":"[REDACTED]"}`, rK},
		{"R22", `{"private_key":"` + rK + `"}`, `{"private_key":"[REDACTED]"}`, rK},
		{"R23", `{"token":"` + rK + `"}`, `{"token":"[REDACTED]"}`, rK},
		{"R24", `\"password\":\"` + rK + `\"`, `\"password\":\"[REDACTED]\"`, rK},
		{"R25", `{'api_key':'` + rK + `'}`, `{'api_key':'[REDACTED]'}`, rK},
		{"R26", `{"api_key": 'v'}`, `{"api_key": '[REDACTED]'}`, "'v'"},
		{"R27", `"api_key":"ab\"cd"`, `"api_key":"[REDACTED]"`, `ab\"cd`},
		{"R28", "api_key=ab/cd+ef==&x=1", "api_key=[REDACTED]&x=1", "ab/cd+ef=="},
		{"R29", "api_key=abc", "api_key=[REDACTED]", "abc"},
		{"R30", "api_key = " + rK, "api_key = [REDACTED]", rK},
		{"R31", "api_key=&x=1", "api_key=&x=1", ""},
		{"R32", `api_key="` + rK + `"&x=1`, `api_key="[REDACTED]"&x=1`, rK},
		{"R33", "api_key=" + rK + "&x=1", "api_key=[REDACTED]&x=1", rK},
		{"R34", "password: hunter two", "password: [REDACTED] two", "hunter"},
		{"R35", "max_output_token: 5", "max_output_token: [REDACTED]", "5"},
		{"R36", "Bearer eyJhbGciOi.AAAA.BBBB=", "Bearer [REDACTED]", "eyJhbGciOi.AAAA.BBBB="},
		{"R37", "Bearer " + rK + "&x=1", "Bearer [REDACTED]&x=1", rK},
		{"R38", `Post "https://h/": Bearer ` + rK + `: refused`, `Post "https://h/": Bearer [REDACTED]: refused`, rK},
		{"R39", "bare sk-ant-api03-" + rK, "bare [REDACTED]", "sk-ant-api03-" + rK},
		{"R40", "gsk_" + rK, "[REDACTED]", "gsk_" + rK},
		{"R41", "hf_" + rK, "[REDACTED]", "hf_" + rK},
		{"R42", rAIza, "[REDACTED]", rAIza},
		{"R43", "eyJhbGciOiJI.AAAAAAA.BBBBBBB", "[REDACTED]", "eyJhbGciOiJI.AAAAAAA.BBBBBBB"},
		{"R44", `Get "https://h/v1?key=` + rAIza + `": dial refused`, `Get "https://h/v1?key=[REDACTED]": dial refused`, rAIza},
		{"R45", "read tcp: x-api-key:" + rK, "read tcp: x-api-key:[REDACTED]", rK},
		{"R46", "https://u:" + rK + "@h/p", "https://[REDACTED]@h/p", "u:" + rK},
		{"R47", "h?key=" + rK + "&x=1", "h?key=[REDACTED]&x=1", rK},
		{"R48", "a&token=" + rK, "a&token=[REDACTED]", rK},
		{"R49", `Post "https://h/?key=` + rK + `": x`, `Post "https://h/?key=[REDACTED]": x`, rK},
		{"R50", "Get x: bearer " + rK + " refused", "Get x: bearer [REDACTED] refused", rK},
		{
			"R51", "dial: Authorization: Bearer " + rK + ": context deadline exceeded",
			"dial: Authorization: Bearer [REDACTED]: context deadline exceeded", rK,
		},
		{"R52", "x: bearer " + rK + ": context canceled", "x: bearer [REDACTED]: context canceled", rK},
		{"R53", "upstream said: Bearer\t" + rK, "upstream said: Bearer [REDACTED]", rK},
		{"R54", `{"error":"bad","api_key":"` + rK + `"}`, `{"error":"bad","api_key":"[REDACTED]"}`, rK},
	}
}

// redactOverlapRows is R55-R60 (AC 16).
func redactOverlapRows() []redactRow {
	return []redactRow{
		{"R55", "Authorization: Bearer " + rK, "Authorization: Bearer [REDACTED]", rK},
		{"R56", "Bearer  " + rK, "Bearer [REDACTED]", rK},
		{"R57", "x-api-key: " + rK, "x-api-key: [REDACTED]", rK},
		{"R58", `{"api_key":"` + rK + `"}`, `{"api_key":"[REDACTED]"}`, rK},
		{"R59", `"api_key":"sk-or-v1-KK`, `"api_key":"[REDACTED]`, "sk-or-v1-KK"},
		// R59b: unterminated and NOT a shape S4 knows, so only the `\z` closer redacts it.
		{"R59b", `"api_key":"abc`, `"api_key":"[REDACTED]`, "abc"},
		// R59c (addition, not in v4): a backslash before a line feed inside a quoted value.
		// Needs (?s) so `\\.` can consume the LF; without it the value is not matched and leaks.
		{"R59c", "\"api_key\":\"ab\\\ncd\"", `"api_key":"[REDACTED]"`, "ab"},
		{"R60", "Authorization: Bearer [REDACTED]", "Authorization: Bearer [REDACTED]", ""},
	}
}

// redactCollateralRows is R61-R70 (AC 17): text that must NOT change.
func redactCollateralRows() []redactRow {
	same := func(id, s string) redactRow { return redactRow{id: id, in: s, want: s} }
	return []redactRow{
		same("R61", "on tokens per day (TPD): Limit 200000, Used 199835, Requested 888. Please try again in 5m12.336s."),
		same("R62", "max_tokens: 5"),
		same("R63", `"tokens"`),
		same("R64", `"token_count":5`),
		same("R65", `"secretary":"x"`),
		same("R66a", "passwords: none"),
		same("R66b", `"secret_santa":"x"`),
		same("R67", "basic knowledge"),
		same("R68", "Basic validation of the basic information"),
		same("R69", `{"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15}}`),
		same("R70", `status 400: {"error":"model not found"}`),
	}
}

func runRedactRows(t *testing.T, rows []redactRow) {
	t.Helper()
	for _, r := range rows {
		t.Run(r.id, func(t *testing.T) {
			if r.secret != "" && !strings.Contains(r.in, r.secret) {
				t.Fatalf("positive control: input %q does not contain secret %q", r.in, r.secret)
			}
			got := redactSecrets(r.in)
			if got != r.want {
				t.Errorf("redactSecrets(%q)\n got  %q\n want %q", r.in, got, r.want)
			}
			if r.secret != "" && strings.Contains(got, r.secret) {
				t.Errorf("output %q still contains secret %q", got, r.secret)
			}
		})
	}
}

// TestRedactSecrets_F1207_37_ExactTable pins R01-R54 byte for byte.
func TestRedactSecrets_F1207_37_ExactTable(t *testing.T) {
	runRedactRows(t, redactSecretRows())
}

// TestRedactSecrets_F1207_37_Overlap pins the S1-S2-S3 overlap and escaping rows.
func TestRedactSecrets_F1207_37_Overlap(t *testing.T) {
	runRedactRows(t, redactOverlapRows())
}

// TestRedactSecrets_F1207_37_NoCollateral: harmless text is byte-identical.
func TestRedactSecrets_F1207_37_NoCollateral(t *testing.T) {
	runRedactRows(t, redactCollateralRows())
}

// TestRedactSecrets_F1207_37_Idempotent: f(f(x)) == f(x) over every table
// input and output.
func TestRedactSecrets_F1207_37_Idempotent(t *testing.T) {
	var all []redactRow
	all = append(all, redactSecretRows()...)
	all = append(all, redactOverlapRows()...)
	all = append(all, redactCollateralRows()...)
	for _, r := range all {
		for _, x := range []string{r.in, r.want} {
			once := redactSecrets(x)
			if twice := redactSecrets(once); twice != once {
				t.Errorf("%s: not a fixed point for %q: once %q twice %q", r.id, x, once, twice)
			}
		}
	}
}

// TestRedactSecrets_F1207_37_LargeAndBinary is a guard-only timing test: RE2
// cannot backtrack, so it has no mutation. Bounds from AC 19.
func TestRedactSecrets_F1207_37_LargeAndBinary(t *testing.T) {
	bin := make([]byte, 64<<10)
	for i := range bin {
		bin[i] = byte(i * 7)
	}
	filler := strings.Repeat("lorem ipsum ", 64<<10/12)
	for name, in := range map[string]string{"filler": filler + " Bearer " + rK, "binary": string(bin)} {
		t.Run("redactSecrets/"+name, func(t *testing.T) {
			start := time.Now()
			_ = redactSecrets(in)
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("redactSecrets(64KiB %s) took %s, bound 10s", name, d)
			}
		})
	}
	mib := make([]byte, 1<<20)
	for i := range mib {
		mib[i] = byte(i * 7)
	}
	fillMiB := []byte(strings.Repeat("x", 1<<20-len(" Bearer "+rK)) + " Bearer " + rK)
	for name, in := range map[string][]byte{"filler": fillMiB, "binary": mib} {
		t.Run("redactedSnippet/"+name, func(t *testing.T) {
			start := time.Now()
			got := redactedSnippet(in, 256)
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("redactedSnippet(1MiB %s) took %s, bound 2s", name, d)
			}
			if len(got) > 256+3 {
				t.Errorf("len = %d, want <= 259", len(got))
			}
			if strings.Contains(got, "KKKK") {
				t.Errorf("snippet leaks the key: %q", got)
			}
		})
	}
}

// [F1207-51] TestRedactBounded_F1207_51_ShortInputUnchangedShape: a short
// input is redacted but never gets the "..." marker.
func TestRedactBounded_F1207_51_ShortInputUnchangedShape(t *testing.T) {
	in := strings.Repeat("x", 1000) + " Bearer KKKKKKKKKK"
	if !strings.Contains(in, "KKKKKKKKKK") {
		t.Fatal("positive control: input lacks the secret")
	}
	want := strings.Repeat("x", 1000) + " Bearer [REDACTED]"
	got := redactBounded(in, 1024)
	if got != want {
		t.Errorf("got len %d %q, want len %d", len(got), got, len(want))
	}
	if len(got) != 1018 {
		t.Errorf("len = %d, want 1018", len(got))
	}
}

// [F1207-51] TestRedactBounded_F1207_51_KeyStraddlesCut: a key that crosses
// byte n is replaced whole (redact first, cut second).
func TestRedactBounded_F1207_51_KeyStraddlesCut(t *testing.T) {
	pad := func(k int) string { return strings.Repeat("x", k-1) + " " }
	const keyPart = "\"api_key\":\"sk-or-v1-KKKKKKKKKKKK\"}"
	if len(keyPart) != 34 {
		t.Fatalf("keyPart len = %d, want 34", len(keyPart))
	}
	t.Run("a exact", func(t *testing.T) {
		in := pad(1001) + keyPart
		got := redactBounded(in, 1024)
		want := pad(1001) + "\"api_key\":\"[REDACTED]\"}"
		if got != want || len(got) != 1024 {
			t.Errorf("got len %d tail %q, want len 1024 %q", len(got), got[len(got)-30:], want[len(want)-30:])
		}
	})
	t.Run("s1 sweep key field", func(t *testing.T) {
		for k := 900; k <= 1100; k++ {
			got := redactBounded(pad(k)+keyPart, 1024)
			if strings.Contains(got, "KKKK") || len(got) > 1027 {
				t.Fatalf("k=%d: leak or too long (len %d)", k, len(got))
			}
		}
	})
	t.Run("s2 sweep bare sk-", func(t *testing.T) {
		for k := 900; k <= 1100; k++ {
			got := redactBounded(pad(k)+"sk-KKKKKKKKKKKK", 1024)
			if strings.Contains(got, "KKKK") || len(got) > 1027 {
				t.Fatalf("k=%d: leak or too long (len %d): %q", k, len(got), got[len(got)-20:])
			}
		}
	})
	t.Run("b", func(t *testing.T) {
		got := redactBounded(pad(1013)+keyPart, 1024)
		want := pad(1013) + "\"api_key\":\"..."
		if got != want || len(got) != 1027 {
			t.Errorf("got len %d, want len 1027 %q", len(got), want[len(want)-20:])
		}
	})
	t.Run("c", func(t *testing.T) {
		got := redactBounded(strings.Repeat("x", 1016)+" Bearer sk-or-v1-KKKKKKKKKKKK", 1024)
		want := strings.Repeat("x", 1016) + " Bearer ..."
		if got != want || len(got) != 1027 {
			t.Errorf("got len %d, want len 1027", len(got))
		}
	})
	t.Run("d key longer than window", func(t *testing.T) {
		got := redactBounded(strings.Repeat("x", 1000)+" Bearer "+strings.Repeat("K", 6000), 1024)
		want := strings.Repeat("x", 1000) + " Bearer [REDACTED]"
		if got != want {
			t.Errorf("got len %d, want %d", len(got), len(want))
		}
	})
}

// [F1207-51] TestRedact_F1207_51_NoUnboundedCallers: no non-test file of this
// package except redact.go calls redactSecrets; redact.go itself does (the
// scanner is not vacuous).
func TestRedact_F1207_51_NoUnboundedCallers(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := func(file string) int {
		f, perr := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if perr != nil {
			t.Fatalf("parse %s: %v", file, perr)
		}
		n := 0
		ast.Inspect(f, func(node ast.Node) bool {
			if c, ok := node.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "redactSecrets" {
					n++
				}
			}
			return true
		})
		return n
	}
	if got := calls("redact.go"); got < 1 {
		t.Fatalf("positive control: redact.go has %d redactSecrets calls, want >= 1", got)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "redact.go" {
			continue
		}
		if n := calls(f); n != 0 {
			t.Errorf("%s calls redactSecrets %d time(s); use redactBounded", f, n)
		}
	}
}

// redactF52Rows is R72-R73 (the shapes F1207-52 now redacts).
func redactF52Rows() []redactRow {
	return []redactRow{
		{"R72a", `{"accessToken":"` + rK + `"}`, `{"accessToken":"[REDACTED]"}`, rK},
		{"R72b", `{"refreshToken": "` + rK + `"}`, `{"refreshToken": "[REDACTED]"}`, rK},
		{"R72c", `{"idToken":'` + rK + `'}`, `{"idToken":'[REDACTED]'}`, rK},
		{"R72d", `{"auth_token":"` + rK + `"}`, `{"auth_token":"[REDACTED]"}`, rK},
		{"R73", "{\"api_key\":\n\"" + rK + "\"}", "{\"api_key\":\n\"[REDACTED]\"}", rK},
	}
}

// redactF52NoCollateralRows is R75a-g: input must equal output.
func redactF52NoCollateralRows() []redactRow {
	same := func(id, s string) redactRow { return redactRow{id: id, in: s, want: s} }
	return []redactRow{
		same("R75a", `{"idTokens":"x"}`),
		same("R75b", `{"author":"x"}`),
		same("R75c", `{"mytokenizer":"x"}`),
		same("R75d", `{"tokenType":"Bearer"}`),
		same("R75e", "token=5"),
		same("R75f", "token: 5"),
		same("R75g", "prompt_tokens=5"),
	}
}

// [F1207-52] TestRedactSecrets_F1207_52_CamelAndNewline: camelCase token keys
// and colon-then-newline values are redacted.
func TestRedactSecrets_F1207_52_CamelAndNewline(t *testing.T) {
	runRedactRows(t, redactF52Rows())
}

// [F1207-52] TestRedactSecrets_F1207_52_NoCollateral: harmless look-alikes
// stay byte-identical.
func TestRedactSecrets_F1207_52_NoCollateral(t *testing.T) {
	runRedactRows(t, redactF52NoCollateralRows())
}

// [F1207-52] TestRedactSecrets_F1207_52_KnownResidual pins the residuals and
// the accepted over-redaction. A later fix turns these red and forces the
// comment above buildRedactRules to be updated.
func TestRedactSecrets_F1207_52_KnownResidual(t *testing.T) {
	t.Run("R76 over-redaction", func(t *testing.T) {
		in := "secret:\n\"quoted\" is shown"
		want := "secret:\n\"[REDACTED]\" is shown"
		if got := redactSecrets(in); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	for _, r := range []struct{ id, in string }{
		{"R78", "api_key:\n" + rK},
		{"R78b", `{"sessionToken":"` + rK + `"}`},
		{"R78c", `{"bearerToken":"` + rK + `"}`},
		{"R78d", `{"csrfToken":"` + rK + `"}`},
	} {
		t.Run(r.id+" secret stays", func(t *testing.T) {
			if !strings.Contains(r.in, rK) {
				t.Fatal("positive control: input lacks the secret")
			}
			got := redactSecrets(r.in)
			if got != r.in {
				t.Errorf("got %q, want unchanged %q", got, r.in)
			}
			if !strings.Contains(got, rK) {
				t.Errorf("residual no longer pinned: %q", got)
			}
		})
	}
}

// [F1207-52] TestRedactSecrets_F1207_52_Idempotent: F52-79 reruns the existing
// tables, F52-80 checks the fixed point over every F52 input and output.
func TestRedactSecrets_F1207_52_Idempotent(t *testing.T) {
	t.Run("F52-79", func(t *testing.T) {
		runRedactRows(t, redactSecretRows())
		runRedactRows(t, redactOverlapRows())
		runRedactRows(t, redactCollateralRows())
	})
	t.Run("F52-80", func(t *testing.T) {
		all := append(redactF52Rows(), redactF52NoCollateralRows()...)
		all = append(all,
			redactRow{id: "R76", in: "secret:\n\"quoted\" is shown"},
			redactRow{id: "R78", in: "api_key:\n" + rK},
			redactRow{id: "R78b", in: `{"sessionToken":"` + rK + `"}`})
		for _, r := range all {
			for _, x := range []string{r.in, r.want} {
				once := redactSecrets(x)
				if twice := redactSecrets(once); twice != once {
					t.Errorf("%s: not a fixed point for %q: once %q twice %q", r.id, x, once, twice)
				}
			}
		}
	})
}

const rZ = "ZZZZZZZZZZ"

// redactF58Rows is R71-R98 (every string in a secret-key array is redacted).
// A row whose input holds rZ and whose output does not also asserts rZ is gone.
func redactF58Rows() []redactRow {
	same := func(id, s string) redactRow { return redactRow{id: id, in: s, want: s} }
	return []redactRow{
		{"R71", `{"X-Api-Key":["` + rK + `"]}`, `{"X-Api-Key":["[REDACTED]"]}`, rK},
		{"R77", `{"X-Api-Key":["` + rK + `","` + rZ + `"]}`, `{"X-Api-Key":["[REDACTED]","[REDACTED]"]}`, rK},
		same("F58-R79", `{"X-Api-Key":[]}`),
		same("F58-R79b", `{"api_key":[1,2,3]}`),
		{"F58-R80a", `{"api_key":["` + rK + `",12,"` + rZ + `"]}`, `{"api_key":["[REDACTED]",12,"[REDACTED]"]}`, rK},
		{"F58-R80b", `{"api_key":[12,"` + rK + `"]}`, `{"api_key":[12,"[REDACTED]"]}`, rK},
		{"R98a", `{"api_key":[null,true,1.5e3,"` + rK + `"]}`, `{"api_key":[null,true,1.5e3,"[REDACTED]"]}`, rK},
		same("R98b", `{"api_key":[true,false]}`),
		{"R73b", `{"X-Api-Key": [ "` + rK + `" ]}`, `{"X-Api-Key": [ "[REDACTED]" ]}`, rK},
		{"R73d", `{"api_key":[ "` + rK + `" , '` + rZ + `' ]}`, `{"api_key":[ "[REDACTED]" , '[REDACTED]' ]}`, rK},
		{"R73c", `{"Authorization":["Bearer ` + rK + `"]}`, `{"Authorization":["[REDACTED]"]}`, rK},
		{"R81", `{"api_key":["a]b","` + rK + `"]}`, `{"api_key":["[REDACTED]","[REDACTED]"]}`, rK},
		{"R81b", `{"api_key":["x","a]b","` + rK + `"]}`, `{"api_key":["[REDACTED]","[REDACTED]","[REDACTED]"]}`, rK},
		{"R82", "{\"api_key\":\n[\n\"" + rK + "\",\n\"" + rZ + "\"\n]}", "{\"api_key\":\n[\n\"[REDACTED]\",\n\"[REDACTED]\"\n]}", rK},
		{"R83", `{\"api_key\":[\"` + rK + `\",\"` + rZ + `\"]}`, `{\"api_key\":[\"[REDACTED]\",\"[REDACTED]\"]}`, rK},
		{"R84", `{"api_key":["` + rK + `","` + rZ + `"`, `{"api_key":["[REDACTED]","[REDACTED]"`, rK},
		{"R91", `{"api_key":["` + rK + `\"`, `{"api_key":["[REDACTED]`, rK},
		{"R92", `{"api_key":["` + rK + `\\"]}`, `{"api_key":["[REDACTED]"]}`, rK},
		{"R93", `{"api_key":['` + rK + `\'`, `{"api_key":['[REDACTED]`, rK},
		{"R74a", `api_key = ["` + rK + `"]`, `api_key = [REDACTED]"[REDACTED]"]`, rK},
		{"R74b", `api_key = ["` + rK + `","` + rZ + `"]`, `api_key = [REDACTED]"[REDACTED]","[REDACTED]"]`, rK},
		{
			"R85", `{"token":["` + rK + `","` + rZ + `"],"api_key":"` + rK + `"}`,
			`{"token":["[REDACTED]","[REDACTED]"],"api_key":"[REDACTED]"}`, rK,
		},
		{"R94a", `X-Api-Key: ["` + rK + `","` + rZ + `"]`, `X-Api-Key: [REDACTED]"[REDACTED]","[REDACTED]"]`, rK},
		{"R94b", `X-Api-Key: ["` + rK + `"]`, `X-Api-Key: [REDACTED]"[REDACTED]"]`, rK},
		{"R94c", `Authorization: ["Bearer ` + rK + `"]`, `Authorization: [REDACTED]"[REDACTED]"]`, rK},
		{"R94d1", `proxy-authorization: ["` + rK + `"]`, `proxy-authorization: [REDACTED]"[REDACTED]"]`, rK},
		{"R94d2", `anthropic-organization-id: ["org-` + rK + `"]`, `anthropic-organization-id: [REDACTED]"[REDACTED]"]`, rK},
		{"R94e", `x-api-key: [` + rK + `]`, `x-api-key: [REDACTED]`, rK},
	}
}

// redactF58NoCollateralRows is R86: arrays under non-secret keys stay.
func redactF58NoCollateralRows() []redactRow {
	same := func(id, s string) redactRow { return redactRow{id: id, in: s, want: s} }
	return []redactRow{
		same("R86a", `{"models":["a","b"]}`),
		same("R86b", `{"max_tokens":["a"]}`),
		same("R86c", `{"tokens":["a"]}`),
		same("R86d", `{"prompt_tokens":["a","b"]}`),
		{"R86e", `{"X-Api-Key":["` + rK + `"],"models":["m1","m2"]}`, `{"X-Api-Key":["[REDACTED]"],"models":["m1","m2"]}`, rK},
	}
}

// [F1207-58] TestRedactSecrets_F1207_58_Arrays: every string in a secret-key
// array becomes [REDACTED]; numbers and literals stay.
func TestRedactSecrets_F1207_58_Arrays(t *testing.T) {
	for _, r := range redactF58Rows() {
		t.Run(r.id, func(t *testing.T) {
			if r.secret != "" && !strings.Contains(r.in, r.secret) {
				t.Fatalf("positive control: input %q lacks secret %q", r.in, r.secret)
			}
			got := redactSecrets(r.in)
			if got != r.want {
				t.Errorf("redactSecrets(%q)\n got  %q\n want %q", r.in, got, r.want)
			}
			if r.secret != "" && strings.Contains(got, r.secret) {
				t.Errorf("output %q still contains secret %q", got, r.secret)
			}
			if strings.Contains(r.in, rZ) && !strings.Contains(r.want, rZ) && strings.Contains(got, rZ) {
				t.Errorf("output %q still contains second secret %q", got, rZ)
			}
		})
	}
}

// [F1207-58] TestRedactSecrets_F1207_58_NoCollateral: R86.
func TestRedactSecrets_F1207_58_NoCollateral(t *testing.T) {
	runRedactRows(t, redactF58NoCollateralRows())
}

// [F1207-58] TestRedactSecrets_F1207_58_KnownResidual pins R87, R95, R96 and
// R97 with their exact output; a later fix turns them red and forces the
// residual comment above buildRedactRules to be updated.
func TestRedactSecrets_F1207_58_KnownResidual(t *testing.T) {
	cases := []struct {
		id, in, want string
		stays        string // text that must still be present (the residual)
	}{
		{"R87", `{"api_key":[{"v":"` + rK + `"}]}`, `{"api_key":[{"v":"` + rK + `"}]}`, rK},
		{"R95a", `{"api_key":[["` + rK + `"]]}`, `{"api_key":[["` + rK + `"]]}`, rK},
		{"R95b", `{"api_key":[["a"],"` + rZ + `"]}`, `{"api_key":[["a"],"` + rZ + `"]}`, rZ},
		{"R95c", `{"api_key":["a",["` + rK + `"],"` + rZ + `"]}`, `{"api_key":["[REDACTED]",["[REDACTED]"],"` + rZ + `"]}`, rZ},
		{"R96", `{"api_key":["a",{"v":"` + rK + `"}]}`, `{"api_key":["[REDACTED]",{"[REDACTED]":"[REDACTED]"}]}`, ""},
		{"R97", `map[X-Api-Key:[` + rK + ` ` + rZ + `]]`, `map[X-Api-Key:[REDACTED] ` + rZ + `]]`, rZ},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			if got := redactSecrets(c.in); got != c.want {
				t.Errorf("redactSecrets(%q)\n got  %q\n want %q", c.in, got, c.want)
			}
			if c.stays != "" && !strings.Contains(redactSecrets(c.in), c.stays) {
				t.Errorf("residual %q no longer present", c.stays)
			}
		})
	}
}

// [F1207-58] TestRedactSecrets_F1207_58_Idempotent: row 89, f(f(x)) == f(x)
// over every input and output of R71-R98 and R86-R97.
func TestRedactSecrets_F1207_58_Idempotent(t *testing.T) {
	all := append(redactF58Rows(), redactF58NoCollateralRows()...)
	for _, x := range []string{
		`{"api_key":[{"v":"` + rK + `"}]}`, `{"api_key":[["` + rK + `"]]}`,
		`{"api_key":["a",["` + rK + `"],"` + rZ + `"]}`, `{"api_key":["a",{"v":"` + rK + `"}]}`,
		`map[X-Api-Key:[` + rK + ` ` + rZ + `]]`,
	} {
		all = append(all, redactRow{id: "residual", in: x})
	}
	for _, r := range all {
		for _, x := range []string{r.in, r.want} {
			once := redactSecrets(x)
			if twice := redactSecrets(once); twice != once {
				t.Errorf("%s: not a fixed point for %q: once %q twice %q", r.id, x, once, twice)
			}
		}
	}
}

// [F1207-58] TestRedactSecrets_F1207_58_Cost is a guard-only timing test
// (AC 90, 90b): quadratic-looking array shapes stay far under the bound.
func TestRedactSecrets_F1207_58_Cost(t *testing.T) {
	cases := map[string]string{
		"strings":   `{"api_key":[` + strings.Repeat(`"a",`, 4096),
		"no_string": strings.Repeat(`{"api_key":[1,`, 4096),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			_ = redactSecrets(in)
			d := time.Since(start)
			t.Logf("%s: %d bytes in %s", name, len(in), d)
			if d > 10*time.Second {
				t.Errorf("took %s, bound 10s", d)
			}
		})
	}
}

// [F1207-54] TestDocs_F1207_54_RedactionClaimMatchesCode ties the doc's claim
// about where error text is redacted to what the code does.
func TestDocs_F1207_54_RedactionClaimMatchesCode(t *testing.T) {
	b, err := os.ReadFile("../../docs/openrouter-fallback.md")
	if err != nil {
		t.Fatalf("read doc: %v", err)
	}
	doc := string(b)
	if strings.Contains(doc, "logged or returned") {
		t.Error("doc still claims error text is redacted \"logged or returned\"")
	}
	for _, want := range []string{
		"redacted only at the chain's log sink", "1024 bytes", "array values",
		"Do not log `ErrAllProvidersFailed.Attempts[i].Err` directly",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("doc lacks %q", want)
		}
	}
}

// [SE221-02] TestRedactBounded_SE221_02_InputCutStraddleSweep slides a secret's
// start across the input cut (n + redactSnippetWindowExtra, +-64 bytes) behind
// a long Bearer token that redaction shrinks by ~4000 bytes, and requires that
// no part of the secret reaches the output.
func TestRedactBounded_SE221_02_InputCutStraddleSweep(t *testing.T) {
	// probe is a literal prefix (>= 8 bytes) of the secret that includes the
	// secret material itself. For the URL it covers "https://proxyuser" because
	// the bare "https://" scheme legitimately survives as "https://[REDACTED]@".
	cases := []struct{ name, secret, probe string }{
		{"userinfo", "https://proxyuser:PWSENTINEL9LONGERPASSWORDTAIL@proxy.test/", "https://proxyuser"},
		{"userinfo_semicolon", "https://proxyuser:PWSENTINEL9;LONGERPASSWORDTAIL@proxy.test/", "https://proxyuser"},
		{"aiza", "AIzaSyA1234567890abcdefghijklmnopqrstu", "AIzaSyA1"},
		{"sk", "sk-ABCDEFGHIJKLMNOPQRSTUVWXY", "sk-ABCDE"},
	}
	prefix := "Bearer " + strings.Repeat("K", 4000) + " "
	for _, n := range []int{256, 1024} {
		cut := n + redactSnippetWindowExtra
		for _, tc := range cases {
			if len(tc.probe) < 8 || !strings.HasPrefix(tc.secret, tc.probe) {
				t.Fatalf("%s: probe %q is not a >=8 byte prefix of the secret", tc.name, tc.probe)
			}
			for d := -64; d <= 64; d++ {
				pos := cut + d
				if pos < len(prefix) {
					t.Fatalf("offset %d is inside the Bearer prefix", pos)
				}
				in := prefix + strings.Repeat(" ", pos-len(prefix)) + tc.secret + " tail" + strings.Repeat(" z", 200)
				if len(in) <= cut {
					t.Fatalf("input %d bytes does not exceed the cut %d", len(in), cut)
				}
				if out := redactBounded(in, n); strings.Contains(out, tc.probe) {
					t.Fatalf("n=%d %s d=%+d: output leaks %q: %.120q", n, tc.name, d, tc.probe, out)
				}
				if out := redactedSnippet([]byte(in), n); strings.Contains(out, tc.probe) {
					t.Fatalf("n=%d %s d=%+d: snippet leaks %q: %.120q", n, tc.name, d, tc.probe, out)
				}
			}
		}
	}
}

// [SE221-02] TestRedactedSnippet_SE221_02_MatchesBoundedWhenCut pins that the
// snippet sink hands redactBounded a body one byte wider than its bound, so a
// body that was cut is cut (and its half token dropped) by redactBounded.
func TestRedactedSnippet_SE221_02_MatchesBoundedWhenCut(t *testing.T) {
	secrets := []string{
		"https://proxyuser:PWSENTINEL9LONGERPASSWORDTAIL@proxy.test/",
		"https://proxyuser:PWSENTINEL9;LONGERPASSWORDTAIL@proxy.test/",
		"AIzaSyA1234567890abcdefghijklmnopqrstu",
		"sk-ABCDEFGHIJKLMNOPQRSTUVWXY",
	}
	prefix := "Bearer " + strings.Repeat("K", 4000) + " "
	for _, n := range []int{256, 1024} {
		cut := n + redactSnippetWindowExtra
		for si, secret := range secrets {
			for d := -64; d <= 64; d++ {
				in := prefix + strings.Repeat(" ", cut+d-len(prefix)) + secret + " tail" + strings.Repeat(" z", 200)
				if len(in) <= cut {
					t.Fatalf("input %d bytes does not exceed the cut %d", len(in), cut)
				}
				if got, want := redactedSnippet([]byte(in), n), redactBounded(in, n); got != want {
					t.Fatalf("n=%d secret#%d d=%+d: snippet != bounded:\n got %.100q\nwant %.100q", n, si, d, got, want)
				}
			}
		}
	}
	for _, extra := range []int{0, 1, 2} {
		n := 256
		raw := strings.Repeat("a ", (n+redactSnippetWindowExtra+extra)/2+2)[:n+redactSnippetWindowExtra+extra]
		if got, want := redactedSnippet([]byte(raw), n), redactBounded(raw, n); got != want {
			t.Fatalf("len(raw)=n+%d: snippet != bounded:\n got %.100q\nwant %.100q", redactSnippetWindowExtra+extra, got, want)
		}
	}
}

// [SE221-08] TestRedactBounded_SE221_08_TrimDelimsMatchRedactDelim binds the
// half-token character set to the token delimiter class byte for byte.
func TestRedactBounded_SE221_08_TrimDelimsMatchRedactDelim(t *testing.T) {
	re := regexp.MustCompile("[" + redactDelim + "]")
	for b := 0; b < 128; b++ {
		in := strings.IndexByte(redactTrimDelims, byte(b)) >= 0
		if want := re.MatchString(string(rune(b))); in != want {
			t.Fatalf("byte %d (%q): in redactTrimDelims=%v, matches redactDelim=%v", b, string(rune(b)), in, want)
		}
	}
}

// [SE221-08] TestRedactBounded_SE221_08_ShrinkThenColonOrBackslash puts a ':' or
// '\' (and, as a control, ' ') between a shrunk Bearer token and a secret that
// straddles the input cut.
func TestRedactBounded_SE221_08_ShrinkThenColonOrBackslash(t *testing.T) {
	cases := []struct{ name, secret, probe string }{
		{"userinfo", "https://proxyuser:PWSENTINEL9LONGERPASSWORDTAIL@proxy.test/", "https://proxyuser"},
		{"aiza", "AIzaSyA1234567890abcdefghijklmnopqrstu", "AIzaSyA1"},
		{"sk", "sk-ABCDEFGHIJKLMNOPQRSTUVWXY", "sk-ABCDE"},
	}
	const lead = "x Bearer "
	for _, sep := range []string{":", "\\", " "} {
		for _, n := range []int{256, 1024} {
			cut := n + redactSnippetWindowExtra
			for _, tc := range cases {
				for k := 1; k < len(tc.secret); k++ {
					in := lead + strings.Repeat("K", cut-k-len(lead)-1) + sep + tc.secret + " tail"
					if out := redactBounded(in, n); strings.Contains(out, tc.probe) {
						t.Fatalf("sep=%q n=%d %s k=%d: bounded leaks %q: %.120q", sep, n, tc.name, k, tc.probe, out)
					}
					if out := redactedSnippet([]byte(in), n); strings.Contains(out, tc.probe) {
						t.Fatalf("sep=%q n=%d %s k=%d: snippet leaks %q: %.120q", sep, n, tc.name, k, tc.probe, out)
					}
				}
			}
		}
	}
}

// [SE221-07] TestRedactBounded_SE221_07_DelimInPasswordAtWindowEdge cuts the
// window inside a userinfo password right after a sub-delim that is legal there.
func TestRedactBounded_SE221_07_DelimInPasswordAtWindowEdge(t *testing.T) {
	for _, sep := range []string{";", ",", "&", "'", ")"} {
		for _, n := range []int{256, 1024} {
			head := "https://proxyuser:PWSENTINEL9LONG"
			secret := head + sep + "TAIL@proxy.test/v1/" + strings.Repeat("p", 5000)
			for d := 0; d <= 12; d++ {
				start := n + d - len(head)
				in := strings.Repeat("a", start-1) + " " + secret
				if out := redactBounded(in, n); strings.Contains(out, "proxyuser:PW") {
					t.Fatalf("sep=%q n=%d d=%d: bounded leaks: %.120q", sep, n, d, out)
				}
				if out := redactedSnippet([]byte(in), n); strings.Contains(out, "proxyuser:PW") {
					t.Fatalf("sep=%q n=%d d=%d: snippet leaks: %.120q", sep, n, d, out)
				}
			}
		}
	}
}

// [SE221-07] TestRedactBounded_SE221_07_UncutInputUnchanged pins that the edge
// masking lives only in the cut branch: short inputs are just redactSecrets.
func TestRedactBounded_SE221_07_UncutInputUnchanged(t *testing.T) {
	for _, in := range []string{
		"see https://example.test/docs for details",
		"https://user:pw@host/ path",
		"no url here",
		"go to https://example.test",
	} {
		if got, want := redactBounded(in, 256), redactSecrets(in); got != want {
			t.Fatalf("%q: got %q, want %q", in, got, want)
		}
	}
}
