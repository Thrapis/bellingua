package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Thrapis/bellingua/internal/backup"
	"github.com/Thrapis/bellingua/internal/config"
	"github.com/Thrapis/bellingua/internal/model"
	"github.com/Thrapis/bellingua/internal/store"
)

// fakeCrowdin serves one tiny project (id 7) with a Belarusian target.
func fakeCrowdin(t *testing.T, targets ...string) string {
	if len(targets) == 0 {
		targets = []string{"be"}
	}
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"message":"Unauthorized"}}`)
			return
		}
		switch r.URL.Path {
		case "/api/v2/user":
			fmt.Fprint(w, `{"data":{"id":12}}`)
		case "/api/v2/projects/7/members/12":
			fmt.Fprint(w, `{"data":{"roles":[{"name":"proofreader","permissions":{"languagesAccess":{"be":{"allContent":true}}}}]}}`)
		case "/api/v2/projects/7":
			fmt.Fprintf(w, `{"data":{"id":7,"name":"DRG Rogue","identifier":"Drg-Rogue","sourceLanguageId":"en","targetLanguageIds":%s}}`, `["`+strings.Join(targets, `","`)+`"]`)
		case "/api/v2/projects/7/languages/uk/translations":
			fmt.Fprint(w, `{"data":[{"data":{"stringId":1,"text":"Привіт"}},{"data":{"stringId":2,"text":"Бувай"}}]}`)
		case "/api/v2/projects/7/files":
			fmt.Fprint(w, `{"data":[{"data":{"id":3,"path":"/main/en.xlf"}}]}`)
		case "/api/v2/projects/7/strings":
			fmt.Fprint(w, `{"data":[{"data":{"id":1,"fileId":3,"identifier":"hello","text":"Hello"}},{"data":{"id":2,"fileId":3,"identifier":"bye","text":"Bye"}}]}`)
		case "/api/v2/projects/7/languages/be/translations":
			fmt.Fprint(w, `{"data":[{"data":{"stringId":1,"translationId":900,"user":{"username":"translator"},"text":"Прывітанне","createdAt":"2099-01-01T00:00:00+00:00"}}]}`)
		case "/api/v2/projects/7/approvals":
			fmt.Fprint(w, `{"data":[{"data":{"stringId":1,"translationId":900}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/api/v2"
}

func crowdinServer(t *testing.T, token, base string) *httptest.Server {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Default()
	cfg.Crowdin.Token, cfg.Crowdin.BaseURL = token, base
	bm, _ := backup.NewManager(st, config.Backup{}, slog.New(slog.DiscardHandler))
	ts := httptest.NewServer(New(ctx, st, cfg, nil, bm, nil, slog.New(slog.DiscardHandler)).Handler())
	t.Cleanup(ts.Close)
	return ts
}

func waitDone(t *testing.T, ts *httptest.Server, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, b := do(t, ts, "GET", "/api/jobs", nil)
		var jobs []map[string]any
		if err := json.Unmarshal(b, &jobs); err != nil {
			var wrapped struct{ Jobs []map[string]any }
			if json.Unmarshal(b, &wrapped) != nil {
				t.Fatalf("jobs: %s", b)
			}
			jobs = wrapped.Jobs
		}
		for _, j := range jobs {
			if j["id"] == id && j["status"] != "running" {
				return j
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s never finished: %s", id, b)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Copying a Crowdin project creates the project, links it and pulls strings
// with their states; pulling again is a no-op; the token never comes back.
func TestCrowdinCopyAndPull(t *testing.T) {
	ts := crowdinServer(t, "secret-token", fakeCrowdin(t))

	res, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7, "targetLang": "be"})
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("copy: %d %s", res.StatusCode, b)
	}
	var job map[string]any
	json.Unmarshal(b, &job)
	pid := "/api/projects/" + itoa(int64(job["project"].(float64)))
	if j := waitDone(t, ts, job["id"].(string)); j["status"] != "done" {
		t.Fatalf("pull: %v", j)
	}

	_, b = do(t, ts, "GET", pid, nil)
	var p struct {
		Name, SourceLang, TargetLang string
		Counts                       struct{ Total, Approved, Translated int64 }
	}
	json.Unmarshal(b, &p)
	if p.Name != "DRG Rogue" || p.SourceLang != "en" || p.TargetLang != "be" || p.Counts.Total != 2 || p.Counts.Approved != 1 {
		t.Fatalf("project = %s", b)
	}

	_, b = do(t, ts, "GET", pid+"/crowdin", nil)
	var info struct {
		TokenSet bool
		Link     struct {
			RemoteID   int64
			Identifier string
			LastPull   int64
		}
	}
	json.Unmarshal(b, &info)
	if !info.TokenSet || info.Link.RemoteID != 7 || info.Link.Identifier != "drg-rogue" || info.Link.LastPull == 0 {
		t.Fatalf("link = %s", b)
	}
	if strings.Contains(string(b), "secret-token") {
		t.Error("the token leaked into an API answer")
	}

	// A second pull finds nothing new.
	res, b = do(t, ts, "POST", pid+"/crowdin/pull", nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("pull: %d %s", res.StatusCode, b)
	}
	json.Unmarshal(b, &job)
	j := waitDone(t, ts, job["id"].(string))
	r, _ := j["result"].(map[string]any)
	if j["status"] != "done" || r["Inserted"] != float64(0) || r["Updated"] != float64(0) {
		t.Fatalf("re-pull = %v", j)
	}

	// The same name is refused instead of merged into the other project.
	if res, _ := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7}); res.StatusCode != http.StatusConflict {
		t.Errorf("duplicate copy: %d", res.StatusCode)
	}
}

func TestCrowdinErrors(t *testing.T) {
	base := fakeCrowdin(t)
	// No token configured: a precondition failure that says what to do.
	ts := crowdinServer(t, "", base)
	res, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7})
	if res.StatusCode != http.StatusPreconditionFailed || !strings.Contains(string(b), "BELLINGUA_CROWDIN_TOKEN") {
		t.Errorf("no token: %d %s", res.StatusCode, b)
	}
	// A wrong token is the user's to fix, not a server error.
	ts = crowdinServer(t, "wrong", base)
	res, b = do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7})
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(b), "token was refused") {
		t.Errorf("bad token: %d %s", res.StatusCode, b)
	}
	// The host of a request is never trusted with the token.
	ts = crowdinServer(t, "secret-token", base)
	res, b = do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7, "organization": "evil.example.com/x"})
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("organization with a dot: %d %s", res.StatusCode, b)
	}
	if res, _ := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{}); res.StatusCode != http.StatusBadRequest {
		t.Errorf("no remoteId: %d", res.StatusCode)
	}
	// Pulling a project that is not linked.
	_, pb := do(t, ts, "POST", "/api/projects", map[string]any{"name": "x", "sourceLang": "en", "targetLang": "be"})
	var np struct{ ID int64 }
	json.Unmarshal(pb, &np)
	if res, _ := do(t, ts, "POST", "/api/projects/"+itoa(np.ID)+"/crowdin/pull", nil); res.StatusCode != http.StatusBadRequest {
		t.Errorf("unlinked pull: %d", res.StatusCode)
	}
}

func TestCrowdinLookup(t *testing.T) {
	ts := crowdinServer(t, "secret-token", fakeCrowdin(t))
	_, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7})
	var job map[string]any
	json.Unmarshal(b, &job)
	waitDone(t, ts, job["id"].(string))
	ext := []string{"Origin", "moz-extension://abc-123"}

	// Exact match, found by the identifier the extension reads from the editor URL.
	res, b := do(t, ts, "GET", "/api/crowdin/lookup?project=DRG-Rogue&target=be&text=Hello", nil, ext...)
	var got struct {
		Project lookupProject
		Matches []lookupMatch
	}
	json.Unmarshal(b, &got)
	if res.StatusCode != 200 || len(got.Matches) != 1 || got.Matches[0].Target != "Прывітанне" ||
		got.Matches[0].Score != 100 || got.Matches[0].State != model.Approved || got.Project.TargetLang != "be" {
		t.Fatalf("lookup: %d %s", res.StatusCode, b)
	}
	if res.Header.Get("Access-Control-Allow-Origin") != "moz-extension://abc-123" {
		t.Errorf("extension got no CORS header: %v", res.Header)
	}
	// An untranslated string is not offered as a translation.
	if _, b := do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue&text=Bye", nil); !strings.Contains(string(b), `"matches":[]`) {
		t.Errorf("untranslated source matched: %s", b)
	}
	// A web page gets no CORS permission; unknown project / language are 404.
	if res, _ := do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue&text=Hello", nil, "Origin", "https://evil.example"); res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("a web page origin was allowed")
	}
	if res, _ := do(t, ts, "GET", "/api/crowdin/lookup?project=nope&text=Hello", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown project: %d", res.StatusCode)
	}
	if res, _ := do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue&target=uk&text=Hello", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("other language: %d", res.StatusCode)
	}
	if res, _ := do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue", nil); res.StatusCode != http.StatusBadRequest {
		t.Errorf("no text: %d", res.StatusCode)
	}
	// Preflight: 204 for an extension, nothing for a page.
	res, _ = do(t, ts, "OPTIONS", "/api/crowdin/lookup.json?project=drg-rogue", nil, append(ext, "Access-Control-Request-Method", "GET")...)
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Methods") != "GET" {
		t.Errorf("preflight: %d %v", res.StatusCode, res.Header)
	}
	if res, _ := do(t, ts, "OPTIONS", "/api/crowdin/lookup.json?project=drg-rogue", nil, "Origin", "https://evil.example"); res.StatusCode != http.StatusNotFound {
		t.Errorf("page preflight: %d", res.StatusCode)
	}

	// The whole vocabulary, revalidated by ETag.
	res, b = do(t, ts, "GET", "/api/crowdin/lookup.json?project=drg-rogue", nil, ext...)
	var all struct{ Entries []lookupEntry }
	json.Unmarshal(b, &all)
	if res.StatusCode != 200 || len(all.Entries) != 1 || all.Entries[0].Source != "Hello" || all.Entries[0].Key != "hello" || all.Entries[0].Path != "main/en.xlf" {
		t.Fatalf("lookup.json: %d %s", res.StatusCode, b)
	}
	tag := res.Header.Get("ETag")
	if res, _ := do(t, ts, "GET", "/api/crowdin/lookup.json?project=drg-rogue", nil, "If-None-Match", tag); res.StatusCode != http.StatusNotModified {
		t.Errorf("same ETag: %d", res.StatusCode)
	}
	// minState changes the body, so it must change the tag.
	res, b = do(t, ts, "GET", "/api/crowdin/lookup.json?project=drg-rogue&minState=approved", nil, "If-None-Match", tag)
	if res.StatusCode != 200 || res.Header.Get("ETag") == tag {
		t.Errorf("minState reused the ETag: %d %s", res.StatusCode, b)
	}
}

// A pull can bring reference languages along: they land as extra-language
// texts next to the main one, the dialog is told which languages are on offer,
// and the project's own languages are refused.
func TestCrowdinPullReferenceLanguages(t *testing.T) {
	ts := crowdinServer(t, "secret-token", fakeCrowdin(t, "be", "uk"))
	res, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7, "targetLang": "be"})
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("copy: %d %s", res.StatusCode, b)
	}
	var job map[string]any
	json.Unmarshal(b, &job)
	pid := "/api/projects/" + itoa(int64(job["project"].(float64)))
	waitDone(t, ts, job["id"].(string))

	_, b = do(t, ts, "GET", pid+"/crowdin/languages", nil)
	var langs struct{ Available, Present []string }
	json.Unmarshal(b, &langs)
	if len(langs.Available) != 1 || langs.Available[0] != "uk" || len(langs.Present) != 0 {
		t.Fatalf("languages = %s", b)
	}

	if res, b := do(t, ts, "POST", pid+"/crowdin/pull", map[string]any{"refLangs": []string{"be"}}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("own language accepted: %d %s", res.StatusCode, b)
	}
	res, b = do(t, ts, "POST", pid+"/crowdin/pull", map[string]any{"refLangs": []string{"uk"}})
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("pull: %d %s", res.StatusCode, b)
	}
	json.Unmarshal(b, &job)
	j := waitDone(t, ts, job["id"].(string))
	if j["status"] != "done" {
		t.Fatalf("job: %v", j)
	}
	r, _ := j["result"].(map[string]any)
	refs, _ := r["refs"].([]any)
	if len(refs) != 1 || refs[0].(map[string]any)["stored"].(float64) != 2 {
		t.Fatalf("result = %v", r)
	}
	_, b = do(t, ts, "GET", pid+"/crowdin/languages", nil)
	json.Unmarshal(b, &langs)
	if len(langs.Present) != 1 || langs.Present[0] != "uk" {
		t.Errorf("present = %s", b)
	}
}

// The extension can name the focused line by its Crowdin string id: the unit
// pulled as that string comes first whatever the text says, an untranslated
// one gives nothing, and lookup.json carries the ids.
func TestCrowdinLookupByStringID(t *testing.T) {
	ts := crowdinServer(t, "secret-token", fakeCrowdin(t))
	_, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7})
	var job map[string]any
	json.Unmarshal(b, &job)
	waitDone(t, ts, job["id"].(string))

	var got struct{ Matches []lookupMatch }
	// String 1 is "Hello"; the text sent is something else, the id wins.
	res, b := do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue&stringId=1&text=Bye", nil)
	json.Unmarshal(b, &got)
	if res.StatusCode != 200 || len(got.Matches) != 1 || got.Matches[0].Source != "Hello" || got.Matches[0].Target != "Прывітанне" ||
		got.Matches[0].StringID != 1 || got.Matches[0].Score != 100 {
		t.Fatalf("by id: %d %s", res.StatusCode, b)
	}
	// The id alone is enough; the same unit is not repeated by the text match.
	_, b = do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue&stringId=1&text=Hello", nil)
	got.Matches = nil
	json.Unmarshal(b, &got)
	if len(got.Matches) != 1 {
		t.Errorf("id + text repeated the unit: %s", b)
	}
	_, b = do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue&stringId=1", nil)
	got.Matches = nil
	json.Unmarshal(b, &got)
	if len(got.Matches) != 1 || got.Matches[0].StringID != 1 {
		t.Errorf("id alone: %s", b)
	}
	// String 2 has no translation, string 99 does not exist.
	for _, id := range []string{"2", "99"} {
		if _, b := do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue&stringId="+id, nil); !strings.Contains(string(b), `"matches":[]`) {
			t.Errorf("string %s matched: %s", id, b)
		}
	}
	if res, _ := do(t, ts, "GET", "/api/crowdin/lookup?project=drg-rogue&stringId=abc", nil); res.StatusCode != http.StatusBadRequest {
		t.Errorf("bad id: %d", res.StatusCode)
	}
	var all struct{ Entries []lookupEntry }
	_, b = do(t, ts, "GET", "/api/crowdin/lookup.json?project=drg-rogue", nil)
	json.Unmarshal(b, &all)
	if len(all.Entries) != 1 || all.Entries[0].ID != 1 {
		t.Errorf("lookup.json ids: %s", b)
	}
}

// "Take newer Crowdin translations": off, a pull keeps what was edited here;
// on, Crowdin's different and newer text replaces it (approved too) and the
// job result counts it.
func TestCrowdinPullTakeNewer(t *testing.T) {
	ts := crowdinServer(t, "secret-token", fakeCrowdin(t))
	res, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7})
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("copy: %d %s", res.StatusCode, b)
	}
	var job map[string]any
	json.Unmarshal(b, &job)
	pid := "/api/projects/" + itoa(int64(job["project"].(float64)))
	waitDone(t, ts, job["id"].(string))

	var page unitsPage
	_, b = do(t, ts, "GET", pid+"/units", nil)
	json.Unmarshal(b, &page)
	var hello int64
	for _, r := range page.Rows {
		if r.Key == "hello" {
			hello = r.ID
		}
	}
	if res, b := do(t, ts, "PUT", "/api/units/"+itoa(hello), map[string]any{"target": "Мая версія", "state": "approved"}); res.StatusCode != http.StatusOK {
		t.Fatalf("save: %d %s", res.StatusCode, b)
	}
	target := func() string {
		var u struct{ Tgt []model.Piece }
		_, b := do(t, ts, "GET", "/api/units/"+itoa(hello), nil)
		json.Unmarshal(b, &u)
		if len(u.Tgt) == 0 {
			return ""
		}
		return model.Plain(u.Tgt)
	}
	pull := func(body map[string]any) map[string]any {
		t.Helper()
		res, b := do(t, ts, "POST", pid+"/crowdin/pull", body)
		if res.StatusCode != http.StatusAccepted {
			t.Fatalf("pull: %d %s", res.StatusCode, b)
		}
		json.Unmarshal(b, &job)
		j := waitDone(t, ts, job["id"].(string))
		r, _ := j["result"].(map[string]any)
		return r
	}

	if r := pull(nil); target() != "Мая версія" || r["Newer"].(float64) != 0 {
		t.Fatalf("plain pull changed the local text: %q %v", target(), r)
	}
	if r := pull(map[string]any{"takeNewer": true}); target() != "Прывітанне" || r["Newer"].(float64) != 1 {
		t.Fatalf("takeNewer: %q %v", target(), r)
	}
}

// pushCrowdin is fakeCrowdin plus the write side Push uses. String 1 holds
// translation 900 "Прывітанне" (approved); a POSTed text containing "BAD" is
// refused the way Crowdin refuses a text (400 with a validation message).
type pushRecorder struct {
	mu        sync.Mutex
	added     []map[string]any
	approvals []map[string]any
	edits     [][]map[string]any
}

func pushCrowdin(t *testing.T) (string, *pushRecorder) {
	t.Helper()
	inner, _ := url.Parse(strings.TrimSuffix(fakeCrowdin(t), "/api/v2"))
	proxy := httputil.NewSingleHostReverseProxy(inner)
	rec := &pushRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		write := func(list *[]map[string]any) map[string]any {
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			rec.mu.Lock()
			*list = append(*list, b)
			rec.mu.Unlock()
			return b
		}
		switch {
		case r.URL.Path == "/api/v2/projects/7/translations" && r.Method == http.MethodGet:
			if q.Get("stringId") == "2" {
				rec.mu.Lock()
				for _, added := range rec.added {
					if added["text"] == "Часткова" {
						rec.mu.Unlock()
						fmt.Fprint(w, `{"data":[{"data":{"id":902,"text":"Часткова"}}]}`)
						return
					}
				}
				rec.mu.Unlock()
			}
			if q.Get("stringId") == "1" && q.Get("languageId") == "be" {
				fmt.Fprint(w, `{"data":[{"data":{"id":900,"text":"Прывітанне"}}]}`)
				return
			}
			fmt.Fprint(w, `{"data":[]}`)
		case r.URL.Path == "/api/v2/projects/7/translations" && r.Method == http.MethodPost:
			b := write(&rec.added)
			if strings.Contains(fmt.Sprint(b["text"]), "BAD") {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"errors":[{"error":{"key":"text","errors":[{"code":"invalid","message":"Translation is not valid"}]}}]}`)
				return
			}
			if b["text"] == "Часткова" {
				fmt.Fprint(w, `{"data":{"id":902}}`)
				return
			}
			fmt.Fprint(w, `{"data":{"id":901,"text":"x"}}`)
		case r.URL.Path == "/api/v2/projects/7/translations" && r.Method == http.MethodPatch:
			var ops []map[string]any
			json.NewDecoder(r.Body).Decode(&ops)
			rec.mu.Lock()
			rec.edits = append(rec.edits, ops)
			rec.mu.Unlock()
			fmt.Fprint(w, `{"data":[{"data":{"id":900}}]}`)
		case r.URL.Path == "/api/v2/projects/7/approvals" && q.Get("translationId") != "":
			if q.Get("translationId") == "900" {
				fmt.Fprint(w, `{"data":[{"data":{"id":1,"translationId":900}}]}`)
				return
			}
			fmt.Fprint(w, `{"data":[]}`)
		case r.URL.Path == "/api/v2/projects/7/approvals" && r.Method == http.MethodPost:
			if b := write(&rec.approvals); b["translationId"] == float64(902) {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":{"message":"Approval forbidden"}}`)
				return
			}
			fmt.Fprint(w, `{"data":{"id":2}}`)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/api/v2", rec
}

// Push to Crowdin from the editor: the saved text goes to its string, an
// approved unit is approved there too, the push is remembered (current until
// the text changes again), and a text Crowdin refuses comes back with its reason.
func TestCrowdinPushUnit(t *testing.T) {
	base, rec := pushCrowdin(t)
	ts := crowdinServer(t, "secret-token", base)
	_, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7})
	var job map[string]any
	json.Unmarshal(b, &job)
	pid := "/api/projects/" + itoa(int64(job["project"].(float64)))
	waitDone(t, ts, job["id"].(string))
	var page unitsPage
	_, b = do(t, ts, "GET", pid+"/units", nil)
	json.Unmarshal(b, &page)
	ids := map[string]string{}
	for _, r := range page.Rows {
		ids[r.Key] = itoa(r.ID)
	}
	view := func(id string) unitCrowdin {
		t.Helper()
		var v unitCrowdin
		res, b := do(t, ts, "GET", "/api/units/"+id+"/crowdin", nil)
		if res.StatusCode != 200 || json.Unmarshal(b, &v) != nil {
			t.Fatalf("view: %d %s", res.StatusCode, b)
		}
		return v
	}
	push := func(id string) (int, unitCrowdin, string) {
		t.Helper()
		var v unitCrowdin
		res, b := do(t, ts, "POST", "/api/units/"+id+"/crowdin/push", nil)
		json.Unmarshal(b, &v)
		return res.StatusCode, v, string(b)
	}

	// "bye" (string 2) has no translation yet: nothing to push.
	if v := view(ids["bye"]); !v.Linked || v.StringID != 2 || v.Pushed != nil || !v.ConfirmPush {
		t.Fatalf("bye view = %+v", v)
	}
	if code, _, b := push(ids["bye"]); code != http.StatusBadRequest {
		t.Fatalf("push without text: %d %s", code, b)
	}

	// A translated text is added, not approved.
	if res, b := do(t, ts, "PUT", "/api/units/"+ids["bye"], map[string]any{"target": "Бывай", "state": "translated"}); res.StatusCode != 200 {
		t.Fatalf("save: %d %s", res.StatusCode, b)
	}
	code, v, body := push(ids["bye"])
	if code != 200 || !v.Current || v.Pushed == nil || v.Pushed.TranslationID != 901 || v.Result == nil || !v.Result.Added || v.Result.Approved {
		t.Fatalf("push bye: %d %s", code, body)
	}
	if len(rec.added) != 1 || rec.added[0]["text"] != "Бывай" || rec.added[0]["stringId"] != float64(2) || rec.added[0]["languageId"] != "be" || len(rec.approvals) != 0 {
		t.Fatalf("writes: added %v approvals %v", rec.added, rec.approvals)
	}
	if v := view(ids["bye"]); !v.Current || v.Pushed.Target != "Бывай" {
		t.Fatalf("after push = %+v", v)
	}
	// Editing again makes the push stale.
	do(t, ts, "PUT", "/api/units/"+ids["bye"], map[string]any{"target": "Бывай здаровы", "state": "translated"})
	if v := view(ids["bye"]); v.Current || v.Pushed == nil {
		t.Fatalf("stale push still current: %+v", v)
	}

	// "hello" is approved with Crowdin's own text: nothing added, approval kept.
	code, v, body = push(ids["hello"])
	if code != 200 || v.Result == nil || v.Result.Added || !v.Result.Approved || v.Pushed.TranslationID != 900 || len(rec.added) != 1 || len(rec.approvals) != 0 {
		t.Fatalf("push hello: %d %s; added %v approvals %v", code, body, rec.added, rec.approvals)
	}
	// An approved new text is added and approved.
	do(t, ts, "PUT", "/api/units/"+ids["hello"], map[string]any{"target": "Вітаю", "state": "approved"})
	code, v, body = push(ids["hello"])
	if code != 200 || !v.Result.Added || !v.Result.Approved || len(rec.approvals) != 1 || rec.approvals[0]["translationId"] != float64(901) {
		t.Fatalf("push approved: %d %s; approvals %v", code, body, rec.approvals)
	}

	// Crowdin refuses: the reason reaches the editor, nothing is recorded.
	do(t, ts, "PUT", "/api/units/"+ids["bye"], map[string]any{"target": "BAD text", "state": "translated"})
	code, _, body = push(ids["bye"])
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Translation is not valid") {
		t.Fatalf("refused push: %d %s", code, body)
	}
	if v := view(ids["bye"]); v.Current || v.Pushed.Target != "Бывай" {
		t.Fatalf("refused push recorded: %+v", v)
	}

	// Explicit approval also works for a locally translated unit.
	bye := "/api/units/" + ids["bye"]
	do(t, ts, "PUT", bye, map[string]any{"target": "Да пабачэння", "state": "translated"})
	res, b := do(t, ts, "POST", bye+"/crowdin/push", map[string]any{"approve": true, "savedText": "Да пабачэння"})
	v = unitCrowdin{}
	json.Unmarshal(b, &v)
	if res.StatusCode != 200 || v.Result == nil || !v.Result.Approved || !v.Pushed.Approved {
		t.Fatalf("explicit approval: %d %s", res.StatusCode, b)
	}

	// The edit refuses a stale comparison. A fresh comparison patches the
	// exact translation ID instead of adding a new suggestion.
	hello := "/api/units/" + ids["hello"] + "/crowdin/push"
	edit := map[string]any{"translationId": 900, "text": "old text", "approved": true}
	options := map[string]any{"approve": true, "savedText": "Вітаю", "edit": edit}
	res, b = do(t, ts, "POST", hello, options)
	if res.StatusCode != http.StatusConflict || len(rec.edits) != 0 {
		t.Fatalf("stale edit: %d %s", res.StatusCode, b)
	}
	edit["text"] = "Прывітанне"
	before := len(rec.added)
	res, b = do(t, ts, "POST", hello, options)
	v = unitCrowdin{}
	json.Unmarshal(b, &v)
	if res.StatusCode != 200 || v.Result == nil || !v.Result.Edited || v.Result.Added ||
		v.Pushed.TranslationID != 900 || len(rec.edits) != 1 || len(rec.edits[0]) != 1 || len(rec.added) != before {
		t.Fatalf("edit: %d %s, patch %v", res.StatusCode, b, rec.edits)
	}
	op := rec.edits[0][0]
	if value, _ := op["value"].(map[string]any); op["op"] != "replace" || op["path"] != "/900" || value["text"] != "Вітаю" {
		t.Fatalf("wrong patch: %v", op)
	}

	// Crowdin can accept the text but reject approval. Retrying approval
	// must reuse the translation, and the saved push must reflect the text.
	do(t, ts, "PUT", bye, map[string]any{"target": "Часткова", "state": "translated"})
	for attempt := 0; attempt < 2; attempt++ {
		res, b := do(t, ts, "POST", bye+"/crowdin/push", map[string]any{"approve": true, "savedText": "Часткова"})
		v = unitCrowdin{}
		json.Unmarshal(b, &v)
		if res.StatusCode != 200 || v.Result == nil || !strings.Contains(v.Result.ApprovalError, "Approval forbidden") ||
			v.Result.Added != (attempt == 0) || v.Result.Approved || v.Pushed.Target != "Часткова" {
			t.Fatalf("partial push %d: %d %s", attempt, res.StatusCode, b)
		}
	}
	if len(rec.added) != before+1 {
		t.Fatalf("partial push was added more than once: %v", rec.added)
	}
}

// "Compare with Crowdin" reads the string's translation from Crowdin now:
// string 1 has Crowdin's approved text, string 2 none.
func TestCrowdinCurrentUnit(t *testing.T) {
	ts := crowdinServer(t, "secret-token", fakeCrowdin(t))
	_, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7})
	var job map[string]any
	json.Unmarshal(b, &job)
	pid := "/api/projects/" + itoa(int64(job["project"].(float64)))
	waitDone(t, ts, job["id"].(string))
	var page unitsPage
	_, b = do(t, ts, "GET", pid+"/units", nil)
	json.Unmarshal(b, &page)
	ids := map[string]string{}
	for _, r := range page.Rows {
		ids[r.Key] = itoa(r.ID)
	}
	var cur crowdinCurrent
	res, b := do(t, ts, "GET", "/api/units/"+ids["hello"]+"/crowdin/current", nil)
	json.Unmarshal(b, &cur)
	var metadata map[string]any
	json.Unmarshal(b, &metadata)
	if metadata["translationId"] != float64(900) || metadata["username"] != "translator" || metadata["canApprove"] != true {
		t.Fatalf("comparison metadata: %s", b)
	}
	if res.StatusCode != 200 || !cur.Found || cur.Text != "Прывітанне" || !cur.Approved || cur.StringID != 1 || cur.At == 0 {
		t.Fatalf("hello: %d %s", res.StatusCode, b)
	}
	cur = crowdinCurrent{}
	res, b = do(t, ts, "GET", "/api/units/"+ids["bye"]+"/crowdin/current", nil)
	json.Unmarshal(b, &cur)
	if res.StatusCode != 200 || cur.Found || cur.StringID != 2 {
		t.Fatalf("bye: %d %s", res.StatusCode, b)
	}
}

// The editor opened from a history group lists the units that group changed:
// ?batch=<key> on the units list and count, keyed as /history/days gives it.
func TestUnitsByHistoryBatch(t *testing.T) {
	ts := crowdinServer(t, "secret-token", fakeCrowdin(t))
	_, b := do(t, ts, "POST", "/api/crowdin/projects", map[string]any{"remoteId": 7})
	var job map[string]any
	json.Unmarshal(b, &job)
	pid := "/api/projects/" + itoa(int64(job["project"].(float64)))
	waitDone(t, ts, job["id"].(string))
	var page unitsPage
	_, b = do(t, ts, "GET", pid+"/units", nil)
	json.Unmarshal(b, &page)
	var bye string
	for _, r := range page.Rows {
		if r.Key == "bye" {
			bye = itoa(r.ID)
		}
	}
	if res, b := do(t, ts, "PUT", "/api/units/"+bye, map[string]any{"target": "Бывай", "state": "translated"}); res.StatusCode != 200 {
		t.Fatalf("save: %d %s", res.StatusCode, b)
	}
	var days struct {
		Days []struct {
			Batches []struct{ Key, Origin string }
		}
	}
	_, b = do(t, ts, "GET", pid+"/history/days?tz=0", nil)
	json.Unmarshal(b, &days)
	key := ""
	for _, d := range days.Days {
		for _, bt := range d.Batches {
			if bt.Origin == "edit" {
				key = bt.Key
			}
		}
	}
	if key == "" {
		t.Fatalf("no edit group: %s", b)
	}
	page = unitsPage{}
	res, b := do(t, ts, "GET", pid+"/units?batch="+url.QueryEscape(key), nil)
	json.Unmarshal(b, &page)
	if res.StatusCode != 200 || len(page.Rows) != 1 || itoa(page.Rows[0].ID) != bye {
		t.Fatalf("units?batch: %d %s", res.StatusCode, b)
	}
	var cnt struct{ Count int64 }
	_, b = do(t, ts, "GET", pid+"/count?batch="+url.QueryEscape(key), nil)
	if json.Unmarshal(b, &cnt) != nil || cnt.Count != 1 {
		t.Errorf("count?batch: %s", b)
	}
}
