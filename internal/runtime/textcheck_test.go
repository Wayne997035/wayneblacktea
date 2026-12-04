package runtime_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/google/uuid"
)

const (
	badNUL  = "zq9\x00zq9"
	badUTF8 = "zq9\xffzq9"
)

func TestValidateRunText(t *testing.T) {
	// [F1204-03]
	fields := []struct {
		name string
		set  func(r *runtime.Run, v string)
	}{
		{"Trigger.Type", func(r *runtime.Run, v string) { r.Trigger.Type = v }},
		{"Trigger.Ref", func(r *runtime.Run, v string) { r.Trigger.Ref = v }},
		{"Principal.Kind", func(r *runtime.Run, v string) { r.Principal.Kind = v }},
		{"Principal.ID", func(r *runtime.Run, v string) { r.Principal.ID = v }},
		{"Status", func(r *runtime.Run, v string) { r.Status = runtime.Status(v) }},
		{"ContextDigest", func(r *runtime.Run, v string) { r.ContextDigest = v }},
		{"FinishReason", func(r *runtime.Run, v string) { r.FinishReason = runtime.FinishReason(v) }},
		{"ErrorCode", func(r *runtime.Run, v string) { r.ErrorCode = v }},
	}
	for _, f := range fields {
		for _, bad := range []struct{ kind, val string }{{"nul", badNUL}, {"invalid_utf8", badUTF8}} {
			t.Run(f.name+"/"+bad.kind, func(t *testing.T) {
				r := typicalRun()
				f.set(&r, bad.val)
				err := runtime.ValidateRunText(r)
				if !errors.Is(err, runtime.ErrInvalidText) {
					t.Fatalf("want ErrInvalidText, got %v", err)
				}
				if !strings.Contains(err.Error(), f.name) {
					t.Errorf("error %q should name field %s", err, f.name)
				}
				if strings.Contains(err.Error(), "zq9") {
					t.Errorf("error %q must not carry the field value", err)
				}
			})
		}
	}
	for _, ok := range []struct{ name, val string }{
		{"chinese", "測試文字"},
		{"emoji", "ok \U0001F600"},
		{"empty", ""},
	} {
		t.Run("valid/"+ok.name, func(t *testing.T) {
			r := typicalRun()
			r.Trigger.Ref, r.Principal.ID, r.ContextDigest, r.ErrorCode = ok.val, ok.val, ok.val, ok.val
			if err := runtime.ValidateRunText(r); err != nil {
				t.Fatalf("want nil, got %v", err)
			}
		})
	}
}

func TestValidateTurnText(t *testing.T) {
	// [F1204-03]
	fields := []struct {
		name string
		set  func(tr *runtime.Turn, v string)
	}{
		{"ModelProvider", func(tr *runtime.Turn, v string) { tr.ModelProvider = v }},
		{"ModelID", func(tr *runtime.Turn, v string) { tr.ModelID = v }},
		{"InputDigest", func(tr *runtime.Turn, v string) { tr.InputDigest = v }},
		{"OutputDigest", func(tr *runtime.Turn, v string) { tr.OutputDigest = v }},
		{"FinishReason", func(tr *runtime.Turn, v string) { tr.FinishReason = runtime.FinishReason(v) }},
	}
	for _, f := range fields {
		for _, bad := range []struct{ kind, val string }{{"nul", badNUL}, {"invalid_utf8", badUTF8}} {
			t.Run(f.name+"/"+bad.kind, func(t *testing.T) {
				tr := newTurn(uuid.New(), 1)
				f.set(&tr, bad.val)
				err := runtime.ValidateTurnText(tr)
				if !errors.Is(err, runtime.ErrInvalidText) {
					t.Fatalf("want ErrInvalidText, got %v", err)
				}
				if !strings.Contains(err.Error(), f.name) {
					t.Errorf("error %q should name field %s", err, f.name)
				}
				if strings.Contains(err.Error(), "zq9") {
					t.Errorf("error %q must not carry the field value", err)
				}
			})
		}
	}
	for _, ok := range []struct{ name, val string }{
		{"chinese", "測試文字"},
		{"emoji", "ok \U0001F600"},
		{"empty", ""},
	} {
		t.Run("valid/"+ok.name, func(t *testing.T) {
			tr := newTurn(uuid.New(), 1)
			tr.ModelProvider, tr.ModelID, tr.InputDigest, tr.OutputDigest = ok.val, ok.val, ok.val, ok.val
			if err := runtime.ValidateTurnText(tr); err != nil {
				t.Fatalf("want nil, got %v", err)
			}
		})
	}
}
