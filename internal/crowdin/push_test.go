package crowdin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// pushFake is a Crowdin that holds the translations and approvals of one
// string, and records the writes it got.
type pushFake struct {
	translations map[int64]string // translation id -> text
	approved     map[int64]bool   // translation id -> approved
	added        []map[string]any // bodies of POST /translations
	approvals    []map[string]any // bodies of POST /approvals
	reject       string           // when set, POST /translations answers 400 with this message
}

func (f *pushFake) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no auth", 401)
			return
		}
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/7/translations":
			if q.Get("stringId") != "42" || q.Get("languageId") != "be" {
				t.Errorf("list translations query = %v", q)
			}
			var items []string
			for id, text := range f.translations {
				b, _ := json.Marshal(text)
				items = append(items, fmt.Sprintf(`{"data":{"id":%d,"text":%s}}`, id, b))
			}
			fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(items, ","))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/projects/7/translations":
			var b map[string]any
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				t.Errorf("add body: %v", err)
			}
			f.added = append(f.added, b)
			if f.reject != "" {
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"errors":[{"error":{"key":"text","errors":[{"code":"invalid","message":%q}]}}]}`, f.reject)
				return
			}
			fmt.Fprint(w, `{"data":{"id":500,"text":"x"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/7/approvals":
			var id int64
			fmt.Sscan(q.Get("translationId"), &id)
			if f.approved[id] {
				fmt.Fprintf(w, `{"data":[{"data":{"id":1,"translationId":%d}}]}`, id)
				return
			}
			fmt.Fprint(w, `{"data":[]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/projects/7/approvals":
			var b map[string]any
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				t.Errorf("approve body: %v", err)
			}
			f.approvals = append(f.approvals, b)
			fmt.Fprint(w, `{"data":{"id":2}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.Error(w, "nope", 404)
		}
	}
}

// A new text is added as a translation; approve=false never touches approvals.
func TestPushAddsTranslation(t *testing.T) {
	f := &pushFake{translations: map[int64]string{300: "Старое"}}
	c := fake(t, f.handler(t))
	res, err := c.Push(context.Background(), 7, 42, "be", "Новае", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.TranslationID != 500 || !res.Added || res.Approved {
		t.Fatalf("result = %+v", res)
	}
	if len(f.added) != 1 || f.added[0]["text"] != "Новае" || f.added[0]["languageId"] != "be" || f.added[0]["stringId"] != float64(42) {
		t.Fatalf("added = %v", f.added)
	}
	if len(f.approvals) != 0 {
		t.Fatalf("approved without asking: %v", f.approvals)
	}
}

// A text Crowdin already holds is not added again; approve approves that one.
func TestPushReusesIdenticalAndApproves(t *testing.T) {
	f := &pushFake{translations: map[int64]string{300: "Новае"}}
	c := fake(t, f.handler(t))
	res, err := c.Push(context.Background(), 7, 42, "be", "Новае", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.TranslationID != 300 || res.Added || !res.Approved {
		t.Fatalf("result = %+v", res)
	}
	if len(f.added) != 0 {
		t.Fatalf("identical text added again: %v", f.added)
	}
	if len(f.approvals) != 1 || f.approvals[0]["translationId"] != float64(300) {
		t.Fatalf("approvals = %v", f.approvals)
	}
}

// An approval that exists already is not posted again.
func TestPushKeepsExistingApproval(t *testing.T) {
	f := &pushFake{translations: map[int64]string{300: "Новае"}, approved: map[int64]bool{300: true}}
	c := fake(t, f.handler(t))
	res, err := c.Push(context.Background(), 7, 42, "be", "Новае", true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Approved || len(f.approvals) != 0 {
		t.Fatalf("result %+v, approvals %v", res, f.approvals)
	}
}

// Crowdin's validation message reaches the caller, so the UI can show why.
func TestPushRefusedReason(t *testing.T) {
	f := &pushFake{reject: "Translation contains forbidden symbols"}
	c := fake(t, f.handler(t))
	_, err := c.Push(context.Background(), 7, 42, "be", "Новае", false)
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != 400 || !strings.Contains(ce.Error(), "forbidden symbols") {
		t.Fatalf("err = %v", err)
	}
}

// Current reads one string's translation the way a pull does, filtered by
// stringIds, plus whether that exact translation is approved.
func TestCurrentTranslation(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v2/projects/7/languages/be/translations":
			switch q.Get("stringIds") {
			case "42":
				fmt.Fprint(w, `{"data":[{"data":{"stringId":42,"translationId":5,"user":{"username":"translator"},"text":"Вітаю","createdAt":"2026-01-02T03:04:05+00:00"}}]}`)
			case "43":
				fmt.Fprint(w, `{"data":[{"data":{"stringId":43,"contentType":"application/vnd.crowdin.text+plural","plurals":[{"text":"x"}]}}]}`)
			case "45":
				fmt.Fprint(w, `{"data":[{"data":{"stringId":45,"translationId":6,"text":"Пакуль"}}]}`)
			default:
				fmt.Fprint(w, `{"data":[]}`)
			}
		case "/api/v2/projects/7/approvals":
			switch q.Get("translationId") {
			case "5":
				fmt.Fprint(w, `{"data":[{"data":{"id":1,"stringId":42,"translationId":5}}]}`)
			case "6":
				fmt.Fprint(w, `{"data":[{"data":{"id":2,"stringId":45,"translationId":7}}]}`)
			default:
				t.Errorf("unexpected approval request: %s", r.URL)
			}
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	tr, approved, ok, err := c.Current(context.Background(), 7, 42, "be")
	if err != nil || !ok || tr.ID != 5 || tr.Username != "translator" || tr.Text != "Вітаю" || !approved || tr.At != 1767323045 {
		t.Fatalf("42: %+v approved=%v ok=%v err=%v", tr, approved, ok, err)
	}
	if _, approved, ok, err := c.Current(context.Background(), 7, 45, "be"); err != nil || !ok || approved {
		t.Errorf("45: a different translation was approved; approved=%v ok=%v err=%v", approved, ok, err)
	}
	for _, id := range []int64{43, 44} { // plural, none
		if _, _, ok, err := c.Current(context.Background(), 7, id, "be"); ok || err != nil {
			t.Errorf("%d: ok=%v err=%v", id, ok, err)
		}
	}
}
