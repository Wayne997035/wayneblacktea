package conformance

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TextSearch is one store under test. Titles name the items. Find and Add are
// about one workspace, FindOther and AddOther about another one.
type TextSearch struct {
	Add, AddOther   func(t *testing.T, title, body string)
	Find, FindOther func(t *testing.T, text string, limit int) []string
}

// RunTextSearch checks that a sentence finds the items it is about, the same
// way for every store and both backends. The store must be empty.
// [F1224-732] [F1224-733] [F1224-734] [F1224-735]
func RunTextSearch(t *testing.T, s TextSearch, backend string) {
	t.Helper()
	s.Add(t, "部署流程", "上雲端之前要先跑資料庫遷移,不然服務會一直重啟。")
	s.Add(t, "番茄炒蛋", "先炒蛋再炒番茄。")
	s.Add(t, "Login timeout", "Raise the Session limit when the page keeps timing out.")
	s.Add(t, "值班", "半夜先看部署紀錄。")

	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"chinese sentence":  {"我之前是怎麼處理部署流程的?", []string{"部署流程"}},
		"chinese word":      {"部署", []string{"部署流程", "值班"}},
		"english sentence":  {"How did we fix the login page timing out?", []string{"Login timeout"}},
		"any case, title":   {"LOGIN", []string{"Login timeout"}},
		"any case, body":    {"session", []string{"Login timeout"}},
		"mixed":             {"login 頁面要怎麼修", []string{"Login timeout"}},
		"only common words": {"What did they do about that?", nil},
		"no topic":          {"這是什麼", nil},
		"nothing like it":   {"寵物美容 grooming prices", nil},
	} {
		t.Run(backend+"/"+name, func(t *testing.T) {
			if got := s.Find(t, tc.text, 10); !slices.Equal(got, tc.want) {
				t.Errorf("found %q, want %q", got, tc.want)
			}
		})
	}
	t.Run(backend+"/no text is everything", func(t *testing.T) {
		if got := s.Find(t, "", 10); len(got) != 4 {
			t.Errorf("found %q, want all four", got)
		}
	})
	t.Run(backend+"/best first", func(t *testing.T) {
		var want []string
		for n := 6; n > 0; n-- { // the longer the content, the less one word says
			title := fmt.Sprintf("item %d", n)
			s.Add(t, title, strings.Repeat("字", 40*n)+"順序")
			want = append([]string{title}, want...)
		}
		if got := s.Find(t, "順序", 10); !slices.Equal(got, want) {
			t.Errorf("found %q, want %q", got, want)
		}
	})
	t.Run(backend+"/other workspace", func(t *testing.T) {
		if got := s.FindOther(t, "部署", 10); len(got) != 0 {
			t.Errorf("the other workspace sees %q", got)
		}
		// a better match over there must not take the only place
		s.AddOther(t, "炒蛋", "炒蛋")
		if got := s.Find(t, "炒蛋", 1); !slices.Equal(got, []string{"番茄炒蛋"}) {
			t.Errorf("found %q, want the item of this workspace", got)
		}
	})
}
