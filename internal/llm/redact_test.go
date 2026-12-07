package llm

import (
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
