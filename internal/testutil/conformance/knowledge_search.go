package conformance

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v3/internal/textmatch"
)

// knowledgeSearchItems are title and content, oldest first.
var knowledgeSearchItems = [][2]string{
	{"部署流程踩坑", "上雲端之前要先跑資料庫遷移,不然服務會一直重啟。"},
	{"資料庫備份", "每天凌晨備份一次,保留三十天。"},
	{"週末食譜", "番茄炒蛋要先炒蛋再炒番茄。"},
	{"Railway 部署怎麼做", "先設定環境變數。"},
	{"值班筆記", "半夜被叫起來,先看部署紀錄再看錯誤訊息。"},
	{"goroutine leak", "a goroutine leaks when nobody reads the channel"},
}

type knowledgeSearch func(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error)

// titlesOf runs search and returns the titles it found, in order.
func titlesOf(t *testing.T, search knowledgeSearch, query string, limit int) []string {
	t.Helper()
	items, err := search(context.Background(), query, limit)
	if err != nil {
		t.Fatalf("search %.40q: %v", query, err)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Title)
	}
	return out
}

func addKnowledge(t *testing.T, store knowledge.StoreIface, title, content string) uuid.UUID {
	t.Helper()
	item, err := store.AddItem(context.Background(), knowledge.AddItemParams{Type: "til", Title: title, Content: content})
	if err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	time.Sleep(2 * time.Millisecond) // SQLite keeps milliseconds; of two equal hits the newer comes first
	return item.ID
}

// RunKnowledgeTextSearch checks that text search gives the same results on both
// backends. store must be empty and have a workspace; other is the same
// database seen from another workspace. [F1224-713] [F1224-714] [F1224-715]
func RunKnowledgeTextSearch(t *testing.T, store, other knowledge.StoreIface, backend string) {
	t.Helper()
	ids := map[string]uuid.UUID{}
	for _, it := range knowledgeSearchItems {
		ids[it[0]] = addKnowledge(t, store, it[0], it[1])
	}
	t.Run(backend+"/questions", func(t *testing.T) { knowledgeQuestions(t, store) })
	t.Run(backend+"/recall", func(t *testing.T) { knowledgeRecall(t, store, ids["週末食譜"]) })
	t.Run(backend+"/workspace", func(t *testing.T) { knowledgeWorkspace(t, store, other) })
	t.Run(backend+"/coarse", func(t *testing.T) { knowledgeCoarse(t, store) })
	// the query must carry what fades an item: recall it, and it comes first [F1224-732]
	t.Run(backend+"/used lately first", func(t *testing.T) {
		addKnowledge(t, store, "盆栽甲", "每週澆水一次。")
		addKnowledge(t, store, "盆栽乙", "每週澆水一次。")
		if got := titlesOf(t, store.Search, "盆栽甲", 10); !slices.Equal(got, []string{"盆栽甲"}) {
			t.Fatalf("got %q, want only the older one recalled", got)
		}
		if got := titlesOf(t, store.SearchReadOnly, "盆栽", 10); !slices.Equal(got, []string{"盆栽甲", "盆栽乙"}) {
			t.Errorf("got %q, want the one used lately first", got)
		}
	})
	t.Run(backend+"/long content", func(t *testing.T) {
		addKnowledge(t, store, "長文", strings.Repeat("字", textmatch.ScanRunes-3)+"獨角獸飛行傘")
		if got := titlesOf(t, store.SearchReadOnly, "獨角獸", 10); !slices.Equal(got, []string{"長文"}) {
			t.Errorf("inside the compared part: %q", got)
		}
		if got := titlesOf(t, store.SearchReadOnly, "飛行傘", 10); len(got) != 0 {
			t.Errorf("behind the compared part: %q", got)
		}
		// a word on its own is found there too, after the others [F1224-777]
		addKnowledge(t, store, "長文二", strings.Repeat("abc ", textmatch.ScanRunes/4)+"熱氣球 end")
		addKnowledge(t, store, "短文", "熱氣球")
		if got := titlesOf(t, store.SearchReadOnly, "熱氣球", 10); !slices.Equal(got, []string{"短文", "長文二"}) {
			t.Errorf("a word behind the compared part: %q", got)
		}
		if got := titlesOf(t, store.SearchReadOnly, "熱氣球", 1); !slices.Equal(got, []string{"短文"}) {
			t.Errorf("no room for it: %q", got)
		}
		// notes that hold a part of the query do not crowd it out [F1224-793]
		addKnowledge(t, store, "長文三", strings.Repeat("abc ", textmatch.ScanRunes/4)+"極光觀測站 end")
		addKnowledge(t, store, "部分一", "極光觀測")
		addKnowledge(t, store, "部分二", "極光觀測")
		if got := titlesOf(t, store.SearchReadOnly, "極光觀測站", 2); len(got) != 2 || got[1] != "長文三" {
			t.Errorf("crowded out: %q", got)
		}
		// but those that hold all of it inside a sentence stay
		addKnowledge(t, store, "整句一", "本週去了極光觀測站參觀")
		addKnowledge(t, store, "整句二", "下週再去極光觀測站拍照")
		if got := titlesOf(t, store.SearchReadOnly, "極光觀測站", 2); !slices.Equal(got, []string{"整句二", "整句一"}) {
			t.Errorf("taken from whole matches: %q", got)
		}
		if got := titlesOf(t, store.SearchReadOnly, "極光觀測站", 3); !slices.Equal(got, []string{"整句二", "整句一", "長文三"}) {
			t.Errorf("taken from a part match: %q", got)
		}
	})
	t.Run(backend+"/archived", func(t *testing.T) { // last: it archives everything
		pruner, ok := store.(interface {
			SoftPruneDecayed(ctx context.Context, cutoff time.Time, below float64) (int64, error)
		})
		if !ok {
			t.Fatalf("%T cannot archive", store)
		}
		if _, err := pruner.SoftPruneDecayed(context.Background(), time.Now().Add(time.Hour), 2); err != nil {
			t.Fatalf("SoftPruneDecayed: %v", err)
		}
		if got := titlesOf(t, store.SearchReadOnly, "部署", 10); len(got) != 0 {
			t.Errorf("got %q, want nothing", got)
		}
	})
}

func knowledgeQuestions(t *testing.T, store knowledge.StoreIface) {
	t.Helper()
	// 1,500 different characters: more pairs than one search compares
	var far strings.Builder
	for r := range rune(1500) {
		far.WriteRune('倀' + r)
	}
	for name, tc := range map[string]struct {
		query string
		want  []string
	}{
		"sentence":        {"我之前存過哪些關於部署流程的筆記", []string{"部署流程踩坑", "值班筆記"}},
		"two characters":  {"部署", []string{"Railway 部署怎麼做", "部署流程踩坑", "值班筆記"}},
		"one character":   {"蛋", []string{"週末食譜"}},
		"mixed":           {"Railway 的部署怎麼做比較好", []string{"Railway 部署怎麼做", "部署流程踩坑", "值班筆記"}},
		"english in it":   {"goroutine 為什麼會外洩", []string{"goroutine leak"}},
		"english only":    {"goroutine leak", []string{"goroutine leak"}},
		"one word of two": {"goroutine database", []string{"goroutine leak"}}, // [F1224-738]
		"no topic":        {"這是什麼", nil},
		"nothing like it": {"寵物美容價格", nil},
		"topic at end":    {far.String() + "。資料庫備份要保留幾天", []string{"資料庫備份"}},
		"topic at start":  {"資料庫備份要保留幾天。" + far.String(), []string{"資料庫備份"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := titlesOf(t, store.SearchReadOnly, tc.query, 10); !slices.Equal(got, tc.want) {
				t.Errorf("titles = %q, want %q", got, tc.want)
			}
		})
	}
	// the handler turns this into JSON: nil would be null
	if got, err := store.SearchReadOnly(context.Background(), "寵物美容價格", 10); err != nil || got == nil {
		t.Errorf("no match = %v, %v, want an empty list and not nil", got, err)
	}
}

// Only Search and SearchCoarse count as a recall, once for each item found.
func knowledgeRecall(t *testing.T, store knowledge.StoreIface, id uuid.UUID) {
	t.Helper()
	for i, search := range []knowledgeSearch{store.SearchReadOnly, store.Search, store.SearchCoarse} {
		if got := titlesOf(t, search, "炒蛋怎麼做", 10); len(got) != 1 {
			t.Fatalf("search %d = %q, want one", i, got)
		}
		item, err := store.GetByID(context.Background(), id)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if int(item.RecallCount) != i {
			t.Errorf("recall_count = %d after search %d, want %d", item.RecallCount, i, i)
		}
	}
}

func knowledgeWorkspace(t *testing.T, store, other knowledge.StoreIface) {
	t.Helper()
	if got := titlesOf(t, other.SearchReadOnly, "部署", 10); len(got) != 0 {
		t.Errorf("the other workspace sees %q", got)
	}
	// a better match over there must not take the only place
	addKnowledge(t, other, "炒蛋", "炒蛋")
	if got := titlesOf(t, store.SearchReadOnly, "炒蛋", 1); !slices.Equal(got, []string{"週末食譜"}) {
		t.Errorf("got %q, want the item of this workspace", got)
	}
}

// RunKnowledgeEnglishFound checks searches full-text search answers: every word
// is needed, and nothing is added. store must be empty and have a workspace.
// [F1224-738]
func RunKnowledgeEnglishFound(t *testing.T, store knowledge.StoreIface, backend string) {
	t.Helper()
	addEnglish(t, store)
	for name, tc := range map[string]struct {
		query string
		limit int
		want  []string
	}{
		"both words":     {"login timeout", 10, []string{"Login page", "Login timeout"}},
		"both, one only": {"login timeout", 1, []string{"Login page"}},
		"one item":       {"rounded corners", 10, []string{"Login form"}},
	} {
		if got := titlesOf(t, store.SearchReadOnly, tc.query, tc.limit); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %s: got %q, want %q", backend, name, got, tc.want)
		}
	}
}

// RunKnowledgeEnglishFallback checks questions full-text search has no answer
// to. store must be empty and have a workspace. [F1224-738]
func RunKnowledgeEnglishFallback(t *testing.T, store knowledge.StoreIface, backend string) {
	t.Helper()
	page := addEnglish(t, store)
	const question = "How did we fix the login page timeout?"
	for name, tc := range map[string]struct {
		query string
		limit int
		want  []string
	}{
		"question":          {question, 10, []string{"Login page", "Login timeout"}},
		"limit":             {question, 1, []string{"Login page"}},
		"content only":      {"Why are rounded things ugly?", 10, []string{"Login form"}},
		"one shared word":   {"Did anyone water the garden?", 10, []string{"Water the plants"}},
		"only common words": {"How did we get that to work with the other?", 10, nil},
		"words no item has": {"What should we cook tonight?", 10, nil},
	} {
		if got := titlesOf(t, store.SearchReadOnly, tc.query, tc.limit); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %s: got %q, want %q", backend, name, got, tc.want)
		}
	}
	for name, search := range map[string]knowledgeSearch{"Search": store.Search, "SearchCoarse": store.SearchCoarse} {
		if got := titlesOf(t, search, question, 1); !slices.Equal(got, []string{"Login page"}) {
			t.Errorf("%s: %s: got %q, want the best one", backend, name, got)
		}
	}
	// the quokka and the two above; SearchReadOnly does not count
	if item, err := store.GetByID(context.Background(), page); err != nil || item.RecallCount != 3 {
		t.Errorf("%s: recalled %+v (%v), want 3 times", backend, item, err)
	}
	const zebra = "How did we paint the zebra crossing?"
	addKnowledge(t, store, "Street notes",
		"# Street\n\n## zebra crossing\n\nWhite stripes.\n\n## lamp post\n\nBright at night.\n")
	if got := titlesOf(t, store.SearchReadOnly, zebra, 10); len(got) < 2 {
		t.Errorf("%s: got %q, want the item and its section", backend, got)
	}
	if got := titlesOf(t, store.SearchCoarse, zebra, 10); !slices.Equal(got, []string{"Street notes"}) {
		t.Errorf("%s: coarse: got %q, want the item only", backend, got)
	}
}

// addEnglish stores the English items and returns the first one, which it has
// recalled once: full-text search puts it first, shared words alone would not.
func addEnglish(t *testing.T, store knowledge.StoreIface) (page uuid.UUID) {
	t.Helper()
	page = addKnowledge(t, store, "Login page", "The timeout for login: login again after the timeout, the quokka said so.")
	addKnowledge(t, store, "Login timeout", "Raise it in the settings.")
	addKnowledge(t, store, "Login form", "Rounded corners on every field.")
	addKnowledge(t, store, "Water the plants", "Every week. This is how the timer works with the other network.")
	if got := titlesOf(t, store.Search, "quokka", 10); !slices.Equal(got, []string{"Login page"}) {
		t.Fatalf("got %q, want one item", got)
	}
	return page
}

func knowledgeCoarse(t *testing.T, store knowledge.StoreIface) {
	t.Helper()
	addKnowledge(t, store, "相機筆記", "# 相機\n\n## 光圈設定 aperture\n\n光圈越大景深越淺。\n\n## 快門設定\n\n快門越慢越容易晃動。\n")
	for _, query := range []string{"光圈要怎麼設定", "aperture"} {
		if got := titlesOf(t, store.SearchReadOnly, query, 10); len(got) < 2 {
			t.Fatalf("%s: fine = %q, want the item and its section", query, got)
		}
		if got := titlesOf(t, store.SearchCoarse, query, 10); !slices.Equal(got, []string{"相機筆記"}) {
			t.Errorf("%s: coarse = %q, want only the item", query, got)
		}
	}
}
