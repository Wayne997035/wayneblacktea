package policy

import (
	"context"
	"fmt"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
)

var (
	allKinds   = []string{KindHuman, KindPresence, KindOperator, KindMCPAgent, KindScheduler}
	allEffects = []Effect{EffectRead, EffectCompute, EffectWriteReversible, EffectWriteExternal, EffectDestructive}
)

func req(kind string, e Effect) Request {
	return Request{Principal: Principal{Kind: kind, ID: "t"}, Effect: e, RiskTier: risk.T1, WithinBudget: true}
}

// [F1127-60]
func TestPolicyDecision_ZeroValueIsNotAllow(t *testing.T) {
	t.Run("decision_zero", func(t *testing.T) {
		z := Decision(0)
		if z == Allow || z == RequireConfirmation || z == Deny {
			t.Fatalf("Decision(0) equals a valid decision: %v", z)
		}
	})
	t.Run("effect_zero_value_const", func(t *testing.T) {
		z := Effect(0)
		for _, e := range allEffects {
			if z == e {
				t.Fatalf("Effect(0) equals valid effect %v", e)
			}
		}
	})
	cases := []struct {
		name string
		eff  Effect
	}{{"authorize_effect_zero", 0}, {"authorize_effect_99", Effect(99)}, {"authorize_effect_neg1", Effect(-1)}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := Authorize(context.Background(), req(KindHuman, c.eff))
			if d != Deny || err == nil {
				t.Fatalf("got (%v, %v), want (DENY, non-nil error)", d, err)
			}
		})
	}
	strs := []struct {
		name string
		got  string
		want string
	}{
		{"string_allow", Allow.String(), "ALLOW"},
		{"string_confirm", RequireConfirmation.String(), "REQUIRE_CONFIRMATION"},
		{"string_deny", Deny.String(), "DENY"},
		{"string_read", EffectRead.String(), "READ"},
		{"string_compute", EffectCompute.String(), "COMPUTE"},
		{"string_reversible", EffectWriteReversible.String(), "WRITE_REVERSIBLE"},
		{"string_external", EffectWriteExternal.String(), "WRITE_EXTERNAL"},
		{"string_destructive", EffectDestructive.String(), "DESTRUCTIVE"},
	}
	for _, s := range strs {
		t.Run(s.name, func(t *testing.T) {
			if s.got != s.want {
				t.Fatalf("String() = %q, want %q", s.got, s.want)
			}
		})
	}
	t.Run("string_zero_values", func(t *testing.T) {
		for _, v := range []string{Decision(0).String(), Effect(0).String()} {
			switch v {
			case "ALLOW", "REQUIRE_CONFIRMATION", "DENY", "READ", "COMPUTE", "WRITE_REVERSIBLE", "WRITE_EXTERNAL", "DESTRUCTIVE":
				t.Fatalf("zero value String() = %q is a valid spelling", v)
			}
		}
	})
}

// [F1127-61]
func TestPolicyAuthorize_ReadAlwaysAllow(t *testing.T) {
	modes := []string{"normal", "policy_unavailable", "approval_unavailable"}
	for _, k := range allKinds {
		for _, m := range modes {
			t.Run(k+"_"+m, func(t *testing.T) {
				r := Request{Principal: Principal{Kind: k}, Effect: EffectRead, RiskTier: risk.T0}
				r.PolicyUnavailable = m == "policy_unavailable"
				r.ApprovalLookupUnavailable = m == "approval_unavailable"
				d, err := Authorize(context.Background(), r)
				if d != Allow || err != nil {
					t.Fatalf("got (%v, %v), want (ALLOW, nil)", d, err)
				}
			})
		}
	}
}

// [F1127-62]
func TestPolicyAuthorize_DestructiveAlwaysConfirm(t *testing.T) {
	for _, k := range allKinds {
		t.Run(k, func(t *testing.T) {
			r := req(k, EffectDestructive)
			r.ScopedGrant, r.TargetAutoAllow, r.WithinBudget = true, true, true
			want := Deny
			if k == KindHuman {
				want = RequireConfirmation
			}
			d, err := Authorize(context.Background(), r)
			if d != want || err != nil {
				t.Fatalf("got (%v, %v), want (%v, nil)", d, err, want)
			}
		})
	}
}

// [F1127-63]
func TestPolicyAuthorize_PolicyUnavailable_DeniesClosed(t *testing.T) {
	for _, k := range allKinds {
		for _, e := range allEffects[1:] {
			t.Run(k+"_"+e.String(), func(t *testing.T) {
				r := req(k, e)
				r.PolicyUnavailable = true
				d, err := Authorize(context.Background(), r)
				if d != Deny || err == nil {
					t.Fatalf("got (%v, %v), want (DENY, non-nil error)", d, err)
				}
			})
		}
	}
}

// [F1127-64]
func TestPolicyAuthorize_UnclassifiableRisk_DeniesT7(t *testing.T) {
	for _, tier := range []risk.Tier{risk.T7, risk.Tier(8), risk.Tier(-1)} {
		for _, e := range allEffects {
			for _, k := range []string{KindHuman, KindMCPAgent} {
				t.Run(fmt.Sprintf("tier%d_%s_%s", tier, e, k), func(t *testing.T) {
					r := req(k, e)
					r.RiskTier = tier
					d, err := Authorize(context.Background(), r)
					if d != Deny || err == nil {
						t.Fatalf("got (%v, %v), want (DENY, non-nil error)", d, err)
					}
				})
			}
		}
	}
	for tier := risk.T0; tier <= risk.T6; tier++ {
		t.Run(fmt.Sprintf("valid_tier%d", tier), func(t *testing.T) {
			r := req(KindHuman, EffectCompute)
			r.RiskTier = tier
			d, err := Authorize(context.Background(), r)
			if d != Allow || err != nil {
				t.Fatalf("got (%v, %v), want (ALLOW, nil)", d, err)
			}
		})
	}
}

// [F1127-65]
func TestPolicyAuthorize_ApprovalLookupUnavailable_DeniesClosed(t *testing.T) {
	for _, k := range allKinds {
		for _, e := range []Effect{EffectWriteExternal, EffectDestructive} {
			t.Run(k+"_"+e.String(), func(t *testing.T) {
				r := req(k, e)
				r.ApprovalLookupUnavailable = true
				r.ScopedGrant = true
				d, err := Authorize(context.Background(), r)
				if d != Deny || err == nil {
					t.Fatalf("got (%v, %v), want (DENY, non-nil error)", d, err)
				}
			})
		}
	}
	keep := []struct {
		name string
		kind string
		e    Effect
		want Decision
	}{
		{"human_compute_allow", KindHuman, EffectCompute, Allow},
		{"human_reversible_confirm", KindHuman, EffectWriteReversible, RequireConfirmation},
		{"human_read_allow", KindHuman, EffectRead, Allow},
		{"operator_compute_allow", KindOperator, EffectCompute, Allow}, // [F1203-06]
	}
	for _, c := range keep {
		t.Run(c.name, func(t *testing.T) {
			r := req(c.kind, c.e)
			r.ApprovalLookupUnavailable = true
			d, err := Authorize(context.Background(), r)
			if d != c.want || err != nil {
				t.Fatalf("got (%v, %v), want (%v, nil)", d, err, c.want)
			}
		})
	}
}

// [F1127-66]
func TestPolicyAuthorize_TargetNormalizationFailed_DeniesClosed(t *testing.T) {
	for _, e := range allEffects {
		for _, k := range []string{KindHuman, KindMCPAgent} {
			t.Run(k+"_"+e.String(), func(t *testing.T) {
				r := req(k, e)
				r.TargetNormalizationFailed = true
				d, err := Authorize(context.Background(), r)
				if d != Deny || err == nil {
					t.Fatalf("got (%v, %v), want (DENY, non-nil error)", d, err)
				}
			})
		}
	}
}

// baseExpectations is the A4 table for WithinBudget=true, other flags false.
func baseExpectations() map[[2]string]Decision {
	base := map[[2]string]Decision{}
	set := func(k string, e Effect, d Decision) { base[[2]string{k, e.String()}] = d }
	for _, k := range allKinds {
		set(k, EffectRead, Allow)
		for _, e := range allEffects[1:] {
			set(k, e, Deny)
		}
	}
	set(KindHuman, EffectCompute, Allow)
	set(KindOperator, EffectCompute, Allow)
	set(KindHuman, EffectWriteReversible, RequireConfirmation)
	set(KindHuman, EffectWriteExternal, RequireConfirmation)
	set(KindOperator, EffectWriteExternal, RequireConfirmation)
	set(KindHuman, EffectDestructive, RequireConfirmation)
	return base
}

// [F1127-67]
func TestPolicyAuthorize_DefaultMatrix(t *testing.T) {
	type row struct {
		name                    string
		kind                    string
		eff                     Effect
		budget, autoAllow, gran bool
		want                    Decision
		wantErr                 bool
	}
	var rows []row
	base := baseExpectations()

	for _, k := range allKinds {
		for _, e := range allEffects {
			d, ok := base[[2]string{k, e.String()}]
			if !ok {
				t.Fatalf("no expectation for %s/%s", k, e)
			}
			rows = append(rows, row{name: "base_" + k + "_" + e.String(), kind: k, eff: e, budget: true, want: d})
		}
	}
	rows = append(rows,
		row{name: "human_compute_nobudget", kind: KindHuman, eff: EffectCompute, want: Deny},
		row{name: "operator_compute_nobudget", kind: KindOperator, eff: EffectCompute, want: Deny},
		row{name: "human_reversible_autoallow", kind: KindHuman, eff: EffectWriteReversible, autoAllow: true, want: Allow},
		row{name: "human_external_scopedgrant", kind: KindHuman, eff: EffectWriteExternal, gran: true, want: Allow},
	)
	for _, k := range []string{"user", ""} {
		for _, e := range allEffects {
			rows = append(rows, row{name: "unknown_" + k + "_" + e.String(), kind: k, eff: e, budget: true, want: Deny, wantErr: true})
		}
	}
	for _, k := range []string{KindOperator, KindPresence, KindMCPAgent, KindScheduler} {
		for _, e := range []Effect{EffectWriteReversible, EffectWriteExternal} {
			want := Deny
			if k == KindOperator && e == EffectWriteExternal {
				want = RequireConfirmation
			}
			rows = append(rows, row{
				name: "escalate_" + k + "_" + e.String(), kind: k, eff: e,
				budget: true, autoAllow: true, gran: true, want: want,
			})
		}
	}
	rows = append(rows,
		row{name: "spill_reversible_scopedgrant", kind: KindHuman, eff: EffectWriteReversible, gran: true, want: RequireConfirmation},
		row{name: "spill_external_autoallow", kind: KindHuman, eff: EffectWriteExternal, autoAllow: true, want: RequireConfirmation},
		row{name: "spill_external_nobudget", kind: KindHuman, eff: EffectWriteExternal, want: RequireConfirmation},
	)
	if len(rows) != 50 {
		t.Fatalf("matrix has %d rows, want 50", len(rows))
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			q := Request{
				Principal: Principal{Kind: r.kind}, Effect: r.eff, RiskTier: risk.T1,
				WithinBudget: r.budget, TargetAutoAllow: r.autoAllow, ScopedGrant: r.gran,
			}
			d, err := Authorize(context.Background(), q)
			if d != r.want || (err != nil) != r.wantErr {
				t.Fatalf("got (%v, %v), want (%v, err=%v)", d, err, r.want, r.wantErr)
			}
		})
	}
}
