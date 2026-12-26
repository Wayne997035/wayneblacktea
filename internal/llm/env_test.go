package llm

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// TestBuildChainFromEnv covers acceptance criteria 2-5 from the task brief:
// only-claude → single Claude provider; AI_PROVIDER=openrouter → OpenRouter
// only; explicit fallback list with missing keys → keys filtered upfront.
func TestBuildChainFromEnv(t *testing.T) {
	cases := []struct {
		name      string
		env       map[string]string
		wantNames []string
	}{
		{
			name:      "memory_only_when_no_keys",
			env:       map[string]string{},
			wantNames: []string{},
		},
		{
			name: "claude_only_legacy_path",
			env: map[string]string{
				"CLAUDE_API_KEY": "k",
			},
			wantNames: []string{"claude"},
		},
		{
			name: "ai_provider_openrouter_with_key",
			env: map[string]string{
				"AI_PROVIDER":        "openrouter",
				"OPENROUTER_API_KEY": "k",
				"OPENROUTER_MODEL":   "openrouter/free",
			},
			wantNames: []string{"openrouter"},
		},
		{
			name: "ai_provider_openrouter_without_key_collapses_to_empty",
			env: map[string]string{
				"AI_PROVIDER": "openrouter",
				// No OPENROUTER_API_KEY set.
			},
			wantNames: []string{},
		},
		{
			name: "fallback_list_filters_missing_keys",
			env: map[string]string{
				"AI_FALLBACK_PROVIDERS": "claude,openrouter,groq",
				"OPENROUTER_API_KEY":    "k",
				"OPENROUTER_MODEL":      "openrouter/free",
				// CLAUDE_API_KEY and GROQ_API_KEY deliberately unset.
			},
			wantNames: []string{"openrouter"},
		},
		{
			name: "fallback_list_preserves_order",
			env: map[string]string{
				"AI_FALLBACK_PROVIDERS": "groq,openrouter,claude",
				"GROQ_API_KEY":          "g",
				"OPENROUTER_API_KEY":    "o",
				"OPENROUTER_MODEL":      "openrouter/free",
				"CLAUDE_API_KEY":        "c",
			},
			wantNames: []string{"groq", "openrouter", "claude"},
		},
		{
			name: "openrouter_models_list_parsed",
			env: map[string]string{
				"AI_PROVIDER":        "openrouter",
				"OPENROUTER_API_KEY": "k",
				"OPENROUTER_MODEL":   "openrouter/free",
				"OPENROUTER_MODELS":  "a:free, b:free ,openrouter/free",
			},
			wantNames: []string{"openrouter"},
		},
		{
			name: "unknown_provider_in_fallback_list_skipped",
			env: map[string]string{
				"AI_FALLBACK_PROVIDERS": "claude,bogus,openrouter",
				"CLAUDE_API_KEY":        "c",
				"OPENROUTER_API_KEY":    "o",
				"OPENROUTER_MODEL":      "openrouter/free",
			},
			wantNames: []string{"claude", "openrouter"},
		},
		{
			name: "duplicate_entries_deduped",
			env: map[string]string{
				"AI_FALLBACK_PROVIDERS": "claude,claude,claude",
				"CLAUDE_API_KEY":        "c",
			},
			wantNames: []string{"claude"},
		},
		{
			// Use a non-IP hostname so constructor URL validation passes (DNS is
			// not resolved at construction time, only at SafeDial connect time).
			// "public-api.test" is not in any blocked IP range as an IP literal.
			name: "AI_PROVIDER=openai-compatible with BASE_URL+MODEL set → chain contains openai-compatible",
			env: map[string]string{
				"AI_PROVIDER":                "openai-compatible",
				"OPENAI_COMPATIBLE_BASE_URL": "http://public-api.test:11434",
				"OPENAI_COMPATIBLE_MODEL":    "llama3.2",
			},
			wantNames: []string{"openai-compatible"},
		},
		{
			// [F1207-56] a key with no model is no longer skipped.
			name: "openrouter_key_without_model_uses_default",
			env: map[string]string{
				"AI_PROVIDER":        "openrouter",
				"OPENROUTER_API_KEY": "k",
			},
			wantNames: []string{"openrouter"},
		},
		{
			name: "AI_PROVIDER=openai-compatible with empty BASE_URL → empty chain",
			env: map[string]string{
				"AI_PROVIDER": "openai-compatible",
				// OPENAI_COMPATIBLE_BASE_URL intentionally not set.
			},
			wantNames: []string{},
		},
	}

	allKeys := []string{
		"AI_PROVIDER", "AI_FALLBACK_PROVIDERS",
		"CLAUDE_API_KEY",
		"OPENROUTER_API_KEY", "OPENROUTER_MODEL", "OPENROUTER_MODELS",
		"GROQ_API_KEY", "GROQ_MODEL",
		"OPENAI_COMPATIBLE_BASE_URL",
		"OPENAI_COMPATIBLE_MODEL",
		"OPENAI_COMPATIBLE_API_KEY",
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Reset every relevant env var so cases do not bleed across t.Setenv.
			for _, k := range allKeys {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			chain := BuildChainFromEnv()
			got := chain.Names()
			// Treat nil and empty slice as equivalent so the empty-chain
			// case does not fail on reflect.DeepEqual semantics.
			if len(got) == 0 && len(tc.wantNames) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.wantNames) {
				t.Errorf("Names = %v, want %v", got, tc.wantNames)
			}
		})
	}
}

// TestParseModelsList covers OPENROUTER_MODELS parsing edge cases.
func TestParseModelsList(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   ", nil},
		{"a", []string{"a"}},
		{"a,b,c", []string{"a", "b", "c"}},
		{"a, b , c", []string{"a", "b", "c"}},
		{"a,,b,", []string{"a", "b"}},
	}
	for _, tc := range cases {
		got := parseModelsList(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseModelsList(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// [F1207-56] TestBuildChainFromEnv_F1207_56_DefaultModelDescribe: the chain
// built from a key alone reports openrouter on openrouter/free.
func TestBuildChainFromEnv_F1207_56_DefaultModelDescribe(t *testing.T) {
	for _, k := range []string{
		"AI_PROVIDER", "AI_FALLBACK_PROVIDERS", "CLAUDE_API_KEY", "OPENROUTER_API_KEY",
		"OPENROUTER_MODEL", "OPENROUTER_MODELS", "GROQ_API_KEY", "OPENAI_COMPATIBLE_BASE_URL",
		"OPENAI_COMPATIBLE_MODEL", "OPENAI_COMPATIBLE_API_KEY",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("AI_PROVIDER", "openrouter")
	t.Setenv("OPENROUTER_API_KEY", "k")
	chain := BuildChainFromEnv()
	if got, want := chain.Names(), []string{"openrouter"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Names = %v, want %v", got, want)
	}
	if got, want := chain.Describe(), []string{"openrouter(openrouter/free)"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Describe = %v, want %v", got, want)
	}
}

// resetLLMEnv clears every env var BuildChainFromEnv reads for the test.
func resetLLMEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AI_PROVIDER", "AI_FALLBACK_PROVIDERS", "CLAUDE_API_KEY",
		"OPENROUTER_API_KEY", "OPENROUTER_MODEL", "OPENROUTER_MODELS",
		"GROQ_API_KEY", "GROQ_MODEL",
		"OPENAI_COMPATIBLE_BASE_URL", "OPENAI_COMPATIBLE_MODEL", "OPENAI_COMPATIBLE_API_KEY",
	} {
		t.Setenv(k, "")
	}
}

// [F1207-68] TestBuildChainFromEnv_F1207_68_RedactsUserinfo: the startup WARN
// for a provider-config error no longer carries BASE_URL userinfo, and stays
// bounded.
func TestBuildChainFromEnv_F1207_68_RedactsUserinfo(t *testing.T) {
	const pw = "PWSENTINEL9"
	const warnMsg = `llm: provider config error, skipping" provider=openai-compatible`

	t.Run("control", func(t *testing.T) {
		_, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{BaseURL: "ftp://u:" + pw + "@public-api.test/", Model: "m"})
		if err == nil {
			t.Fatal("want a config error")
		}
		const want = "openai-compatible: BASE_URL" + " must be an http:// or https:// URL"
		if err.Error() != want {
			t.Fatalf("error = %q, want %q", err.Error(), want)
		}
		if strings.Contains(err.Error(), pw) {
			t.Fatal("control: the constructor error echoes the password")
		}
	})
	t.Run("userinfo", func(t *testing.T) {
		resetLLMEnv(t)
		t.Setenv("AI_PROVIDER", "openai-compatible")
		t.Setenv("OPENAI_COMPATIBLE_BASE_URL", "ftp://u:"+pw+"@public-api.test/")
		t.Setenv("OPENAI_COMPATIBLE_MODEL", "m")
		buf := captureLogs(t)
		chain := BuildChainFromEnv()
		if chain.Len() != 0 {
			t.Errorf("chain.Len() = %d, want 0", chain.Len())
		}
		out := buf.String()
		if !strings.Contains(out, warnMsg) {
			t.Errorf("WARN missing: %s", out)
		}
		if strings.Contains(out, pw) {
			t.Errorf("log leaks the password: %s", out)
		}
	})
	t.Run("bounded", func(t *testing.T) {
		resetLLMEnv(t)
		t.Setenv("AI_PROVIDER", "openai-compatible")
		t.Setenv("OPENAI_COMPATIBLE_BASE_URL", "ftp://u:"+pw+"@"+strings.Repeat("h", 5000)+".test/")
		t.Setenv("OPENAI_COMPATIBLE_MODEL", "m")
		buf := captureLogs(t)
		_ = BuildChainFromEnv()
		if buf.Len() >= 1024 {
			t.Errorf("log buffer is %d bytes, want < 1024", buf.Len())
		}
		if strings.Contains(buf.String(), pw) {
			t.Error("log leaks the password")
		}
	})
	t.Run("no_secret_unchanged", func(t *testing.T) {
		resetLLMEnv(t)
		t.Setenv("AI_PROVIDER", "openai-compatible")
		t.Setenv("OPENAI_COMPATIBLE_BASE_URL", "http://public-api.test:11434")
		buf := captureLogs(t)
		chain := BuildChainFromEnv()
		if chain.Len() != 0 {
			t.Errorf("chain.Len() = %d, want 0", chain.Len())
		}
		if !strings.Contains(buf.String(), "OPENAI_COMPATIBLE_MODEL is required") {
			t.Errorf("WARN text mangled or missing: %s", buf.String())
		}
	})
}

// providerWarnMessage returns the message of a slog.Warn call whose message
// contains "provider config error, skipping", or "" for any other node.
func providerWarnMessage(n ast.Node) (*ast.CallExpr, string) {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) < 1 {
		return nil, ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Warn" {
		return nil, ""
	}
	if pkg, isIdent := sel.X.(*ast.Ident); !isIdent || pkg.Name != "slog" {
		return nil, ""
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return nil, ""
	}
	msg, err := strconv.Unquote(lit.Value)
	if err != nil || !strings.Contains(msg, "provider config error, skipping") {
		return nil, ""
	}
	return call, msg
}

// errAttrValue returns the expression logged under the "err" key.
func errAttrValue(call *ast.CallExpr) ast.Expr {
	for i := 1; i+1 < len(call.Args); i++ {
		if k, ok := call.Args[i].(*ast.BasicLit); ok && k.Value == `"err"` {
			return call.Args[i+1]
		}
	}
	return nil
}

// isRedactBoundedCall reports whether e is a call to redactBounded.
func isRedactBoundedCall(e ast.Expr) bool {
	inner, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	fn, ok := inner.Fun.(*ast.Ident)
	return ok && fn.Name == "redactBounded"
}

// [F1207-68] TestBuildChainFromEnv_F1207_68_NoRawErrInWarn is a structural
// guard: three of the four provider-config WARNs cannot be triggered from env
// today, so every such slog.Warn in env.go must log redactBounded(...), never
// the bare err.
func TestBuildChainFromEnv_F1207_68_NoRawErrInWarn(t *testing.T) {
	parsed, err := parser.ParseFile(token.NewFileSet(), "env.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	ast.Inspect(parsed, func(n ast.Node) bool {
		call, msg := providerWarnMessage(n)
		if call == nil {
			return true
		}
		found++
		val := errAttrValue(call)
		switch {
		case val == nil:
			t.Errorf("%q: no \"err\" attribute", msg)
		case !isRedactBoundedCall(val):
			t.Errorf("%q: err value is not redactBounded(...) (raw error logged)", msg)
		}
		return true
	})
	if found != 1 { // [F1224-652] one constructor path, so one warning
		t.Errorf("found %d provider-config WARN calls, want 1 (scanner vacuous or code changed)", found)
	}
}

// [SE221-01] TestBuildChainFromEnv_SE221_01_MalformedBaseURLNoSecret: a
// malformed OPENAI_COMPATIBLE_BASE_URL never puts its credentials in the log,
// whatever shape the malformation takes.
func TestBuildChainFromEnv_SE221_01_MalformedBaseURLNoSecret(t *testing.T) {
	const warnMsg = "provider config error, skipping"
	const leak = "SENTINEL9"
	cases := []struct{ name, url string }{
		{"a_slash_in_password", "https://u:PWSENTINEL9/x@public-api.test/"},
		{"b_space_in_password", "https://u:PW SENTINEL9@public-api.test/"},
		{"c_bad_percent_escape", "https://u:PWSENTINEL9%zz@public-api.test/"},
		{"d_missing_scheme", "u:PWSENTINEL9@public-api.test:11434"},
		{"e_missing_scheme_token_in_user", "PWSENTINEL9@public-api.test"},
		// [F221-11] hostless shapes: parse OK, empty Host.
		{"f_hostless_opaque", "https:TOKENSENTINEL9@gw.example"},
		{"g_hostless_one_slash", "https:/TOKENSENTINEL9@gw.example"},
		{"h_hostless_three_slash", "https:///TOKENSENTINEL9@gw.example"},
		{"i_hostless_user_pass", "https:u:PWSENTINEL9@gw.example"},
		// [F222-01] "@" not parsed as userinfo: non-empty Host, User nil.
		{"j_slash_in_user_token", "https://TOKENSENTINEL9/x@gw.example"},
		{"k_port_digits_then_slash", "https://u:1234/PWSENTINEL9@gw.example"},
		// [F222-05] userinfo parsed, password's unencoded "@" spills into path / query.
		{"l_pw_at_then_slash", "https://u:p@h/PWSENTINEL9@gw.example"},
		{"m_pw_at_then_query", "https://u:p@h?PWSENTINEL9@gw.example"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetLLMEnv(t)
			t.Setenv("AI_PROVIDER", "openai-compatible")
			t.Setenv("OPENAI_COMPATIBLE_BASE_URL", tc.url)
			t.Setenv("OPENAI_COMPATIBLE_MODEL", "m")
			buf := captureLogs(t)
			_ = BuildChainFromEnv()
			if !strings.Contains(buf.String(), warnMsg) {
				t.Fatalf("WARN missing, row is vacuous: %s", buf.String())
			}
			if strings.Contains(buf.String(), leak) {
				t.Errorf("log leaks the secret: %s", buf.String())
			}
		})
	}
	t.Run("native_at_parse_succeeds", func(t *testing.T) {
		resetLLMEnv(t)
		t.Setenv("AI_PROVIDER", "openai-compatible")
		t.Setenv("OPENAI_COMPATIBLE_BASE_URL", "https://u:PW@PWSENTINEL9@public-api.test/")
		t.Setenv("OPENAI_COMPATIBLE_MODEL", "m")
		buf := captureLogs(t)
		_ = BuildChainFromEnv()
		if strings.Contains(buf.String(), leak) {
			t.Errorf("log leaks the secret: %s", buf.String())
		}
	})
}

// ---------------------------------------------------------------------------
// [F1209-22] BuildGenerateClientsFromEnv
// ---------------------------------------------------------------------------

var generateEnvKeys = []string{
	"AI_PROVIDER", "AI_FALLBACK_PROVIDERS",
	"CLAUDE_API_KEY",
	"OPENROUTER_API_KEY", "OPENROUTER_MODEL", "OPENROUTER_MODELS",
	"GROQ_API_KEY", "GROQ_MODEL",
	"OPENAI_COMPATIBLE_BASE_URL", "OPENAI_COMPATIBLE_MODEL", "OPENAI_COMPATIBLE_API_KEY",
}

func setGenerateEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for _, k := range generateEnvKeys {
		t.Setenv(k, "")
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func generateNames(cs []GenerateClient) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Name())
	}
	return out
}

func TestBuildGenerateClientsFromEnv_ThreeProviders(t *testing.T) {
	// [F1209-22] default order claude -> openrouter -> groq. [F1224-650] only
	// claude and groq may receive conversation content.
	setGenerateEnv(t, map[string]string{"CLAUDE_API_KEY": "c", "OPENROUTER_API_KEY": "o", "GROQ_API_KEY": "g"})
	got := BuildGenerateClientsFromEnv()
	if want := []string{claudeProviderName, provGroq}; !reflect.DeepEqual(generateNames(got), want) {
		t.Errorf("names = %v, want %v", generateNames(got), want)
	}
}

func TestBuildGenerateClientsFromEnv_OnlyOpenRouterAndGroq(t *testing.T) {
	// [F1209-22] a missing Claude key is skipped, not an error.
	setGenerateEnv(t, map[string]string{"OPENROUTER_API_KEY": "o", "GROQ_API_KEY": "g", "OPENROUTER_MODELS": "a,b"})
	got := BuildGenerateClientsFromEnv()
	if want := []string{provGroq}; !reflect.DeepEqual(generateNames(got), want) {
		t.Errorf("names = %v, want %v", generateNames(got), want)
	}
	// Separate instances from the Chain's: no shared OpenRouter pointer.
	chain := BuildChainFromEnv()
	for _, jc := range chain.providers {
		if g, ok := any(jc).(GenerateClient); ok && g == got[0] {
			t.Error("generate client shares a pointer with the Chain's instance")
		}
	}
}

func TestBuildGenerateClientsFromEnv_NoKeys_Empty(t *testing.T) {
	// [F1209-22]
	setGenerateEnv(t, nil)
	got := BuildGenerateClientsFromEnv()
	if got == nil || len(got) != 0 {
		t.Errorf("got %v (nil=%v), want a non-nil empty slice", got, got == nil)
	}
}

func TestBuildGenerateClientsFromEnv_RespectsOrder(t *testing.T) {
	// [F1209-22] AI_FALLBACK_PROVIDERS order wins; AI_PROVIDER narrows to one;
	// openai-compatible is never a candidate.
	keys := map[string]string{"CLAUDE_API_KEY": "c", "OPENROUTER_API_KEY": "o", "GROQ_API_KEY": "g"}
	cases := []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"fallback_order", map[string]string{"AI_FALLBACK_PROVIDERS": "openrouter,groq,claude"}, []string{provGroq, claudeProviderName}},
		{"single_provider", map[string]string{"AI_PROVIDER": "groq"}, []string{provGroq}},
		{"openai_compatible_excluded", map[string]string{
			"AI_FALLBACK_PROVIDERS":      "openai-compatible,groq",
			"OPENAI_COMPATIBLE_BASE_URL": "http://public-api.test:11434",
			"OPENAI_COMPATIBLE_MODEL":    "llama3.2",
		}, []string{provGroq}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range keys {
				env[k] = v
			}
			for k, v := range tc.env {
				env[k] = v
			}
			setGenerateEnv(t, env)
			if got := generateNames(BuildGenerateClientsFromEnv()); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("names = %v, want %v", got, tc.want)
			}
		})
	}
}

// [F1224-650] Conversation content goes to Claude and Groq only, whatever the
// environment says. The list can narrow them, never add to them, and the
// background chain is left exactly as it was.
func TestRuntimeProviders_OnlyClaudeAndGroq(t *testing.T) {
	all := map[string]string{
		"CLAUDE_API_KEY": "c", "OPENROUTER_API_KEY": "o", "GROQ_API_KEY": "g",
		"OPENAI_COMPATIBLE_BASE_URL": "http://public-api.test:11434", "OPENAI_COMPATIBLE_MODEL": "llama3.2",
	}
	cases := []struct {
		name      string
		env       map[string]string
		drop      []string
		wantChat  []string
		wantChain []string
	}{
		{
			name:      "list_names_everyone",
			env:       map[string]string{"AI_FALLBACK_PROVIDERS": "openrouter,openai-compatible,groq,claude"},
			wantChat:  []string{provGroq, claudeProviderName},
			wantChain: []string{provOpenRouter, provOpenAICmp, provGroq, claudeProviderName},
		},
		{
			name:      "nothing_set",
			wantChat:  []string{claudeProviderName, provGroq},
			wantChain: []string{claudeProviderName, provOpenRouter, provGroq},
		},
		{
			name:      "single_openrouter",
			env:       map[string]string{"AI_PROVIDER": "openrouter"},
			wantChat:  []string{},
			wantChain: []string{provOpenRouter},
		},
		{
			name:      "single_openai_compatible",
			env:       map[string]string{"AI_PROVIDER": "openai-compatible"},
			wantChat:  []string{},
			wantChain: []string{provOpenAICmp},
		},
		{
			name:      "no_claude_or_groq_key",
			drop:      []string{"CLAUDE_API_KEY", "GROQ_API_KEY"},
			wantChat:  []string{},
			wantChain: []string{provOpenRouter},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range all {
				env[k] = v
			}
			for k, v := range tc.env {
				env[k] = v
			}
			for _, k := range tc.drop {
				delete(env, k)
			}
			setGenerateEnv(t, env)
			got := BuildGenerateClientsFromEnv()
			if got == nil {
				t.Fatal("conversation candidates are nil, want a non-nil slice")
			}
			if names := generateNames(got); !reflect.DeepEqual(names, tc.wantChat) {
				t.Errorf("conversation candidates = %v, want %v", names, tc.wantChat)
			}
			if names := BuildChainFromEnv().Names(); !reflect.DeepEqual(names, tc.wantChain) {
				t.Errorf("chain = %v, want %v", names, tc.wantChain)
			}
		})
	}
}

// [F1224-652] Without a key, or with a broken setting, the one constructor path
// gives a true nil interface; only an unrecognised name is unknown.
func TestNewProviderFromEnv_NilIsUntyped(t *testing.T) {
	setGenerateEnv(t, map[string]string{"OPENAI_COMPATIBLE_BASE_URL": "ftp://public-api.test/", "OPENAI_COMPATIBLE_MODEL": "m"})
	for _, name := range []string{claudeProviderName, provOpenRouter, provGroq, provOpenAICmp} {
		if c, known := newProviderFromEnv(name); c != nil || !known {
			t.Errorf("%s: client=%#v known=%v, want nil and true", name, c, known)
		}
	}
	if c, known := newProviderFromEnv("bogus"); c != nil || known {
		t.Errorf("bogus: client=%#v known=%v, want nil and false", c, known)
	}
}
