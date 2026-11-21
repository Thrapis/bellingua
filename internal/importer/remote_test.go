package importer

import (
	"testing"
	"time"

	"github.com/Thrapis/bellingua/internal/store"

	"github.com/Thrapis/bellingua/internal/model"
)

// ImportFiles follows the tree import's merge rules: a first pull creates the
// files and units with the states Crowdin gave, a second identical pull
// changes nothing, human work survives a pull, a source that disappeared is
// hidden, never deleted.
func TestImportFilesMerge(t *testing.T) {
	ctx, st, p, runner := setup(t)
	pull := func(files ...RemoteFile) Stats {
		t.Helper()
		s, err := ImportFiles(ctx, st, runner, p.ID, files, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	f := func(units ...RemoteUnit) RemoteFile { return RemoteFile{Path: "main/en.xlf", Units: units} }
	hello := RemoteUnit{Key: "hello", Context: "greeting", Source: "Hello", Target: "Прывітанне", HasTarget: true, State: model.Approved}
	bye := RemoteUnit{Key: "bye", Source: "Bye"}
	more := RemoteUnit{Key: "more", Source: "More", Target: "Больш", HasTarget: true, State: model.Translated}

	s := pull(f(hello, bye, more))
	if s.Files != 1 || s.Inserted != 3 {
		t.Fatalf("first pull = %+v", s)
	}
	for key, want := range map[string]model.State{"hello": model.Approved, "bye": model.Untranslated, "more": model.Translated} {
		if got := unitByKey(t, ctx, st, p.ID, key).State; got != want {
			t.Errorf("%s state = %v, want %v", key, got, want)
		}
	}
	files, _ := st.Files(ctx, p.ID)
	if len(files) != 1 || files[0].Path != "main/en.xlf" || files[0].Format != CrowdinCSV {
		t.Fatalf("files = %+v", files)
	}

	if s := pull(f(hello, bye, more)); s.Inserted != 0 || s.Updated != 0 || s.Obsolete != 0 {
		t.Errorf("identical re-pull changed things: %+v", s)
	}

	// A translation written here is not replaced by Crowdin's: bye gets a
	// human text locally, then Crowdin sends another one.
	own := "Бывай"
	if _, err := st.SaveUnit(ctx, unitByKey(t, ctx, st, p.ID, "bye").ID, store.Save{Target: &own, State: model.Translated, Origin: "edit"}, runner); err != nil {
		t.Fatal(err)
	}
	bye2 := bye
	bye2.Target, bye2.HasTarget, bye2.State = "Да пабачэння", true, model.Translated
	// more disappears from Crowdin.
	s = pull(f(hello, bye2))
	if got := unitByKey(t, ctx, st, p.ID, "bye"); model.Plain(got.Target) != "Бывай" {
		t.Errorf("human translation was overwritten: %v", got.Target)
	}
	if s.Obsolete != 1 {
		t.Errorf("removed string: %+v", s)
	}
}

// ImportRemoteLang attaches reference texts to existing units by (path, key):
// a changed source marks the text outdated, unknown files and keys are
// counted, a second run replaces the language, and the project's own
// languages are refused.
func TestImportRemoteLang(t *testing.T) {
	ctx, st, p, runner := setup(t)
	files := []RemoteFile{{Path: "a.xlf", Units: []RemoteUnit{
		{Key: "hello", Source: "Hello", Target: "Прывітанне", HasTarget: true, State: model.Translated},
		{Key: "bye", Source: "Bye"},
	}}}
	if _, err := ImportFiles(ctx, st, runner, p.ID, files, nil, nil); err != nil {
		t.Fatal(err)
	}
	ref := []RemoteFile{
		{Path: "a.xlf", Units: []RemoteUnit{
			{Key: "hello", Source: "Hello", Target: "Привіт", HasTarget: true, State: model.Approved},
			{Key: "bye", Source: "Goodbye", Target: "Бувай", HasTarget: true, State: model.Translated}, // source differs
			{Key: "gone", Source: "x", Target: "y", HasTarget: true, State: model.Translated},
			{Key: "empty", Source: "e"},
		}},
		{Path: "other.xlf", Units: []RemoteUnit{{Key: "k", Source: "s", Target: "t", HasTarget: true}}},
	}
	s, err := ImportRemoteLang(ctx, st, p.ID, "uk", ref)
	if err != nil {
		t.Fatal(err)
	}
	if s.Lang != "uk" || s.Stored != 2 || s.Outdated != 1 || s.UnknownUnits != 1 || s.UnknownFiles != 1 || s.NoTarget != 1 {
		t.Fatalf("stats = %+v", s)
	}
	langs, _ := st.ProjectLangs(ctx, p.ID)
	if len(langs) != 1 || langs[0].Lang != "uk" || langs[0].Units != 2 {
		t.Fatalf("project langs = %+v", langs)
	}
	got, err := st.UnitLangs(ctx, unitByKey(t, ctx, st, p.ID, "hello").ID)
	if err != nil || len(got) != 1 || model.Plain(got[0].Target) != "Привіт" || got[0].State != model.Approved || got[0].Outdated {
		t.Errorf("hello = %+v %v", got, err)
	}
	got, _ = st.UnitLangs(ctx, unitByKey(t, ctx, st, p.ID, "bye").ID)
	if len(got) != 1 || !got[0].Outdated {
		t.Errorf("bye should be outdated: %+v", got)
	}

	// Again with fewer texts: the language is replaced, not merged.
	fewer := []RemoteFile{{Path: "a.xlf", Units: ref[0].Units[:1]}}
	if _, err = ImportRemoteLang(ctx, st, p.ID, "uk", fewer); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.UnitLangs(ctx, unitByKey(t, ctx, st, p.ID, "bye").ID); len(got) != 0 {
		t.Errorf("the old text of bye survived the replacement: %+v", got)
	}
	for _, own := range []string{"ru", "be"} {
		if _, err := ImportRemoteLang(ctx, st, p.ID, own, ref); err == nil {
			t.Errorf("the project's own language %s was accepted", own)
		}
	}
}

// A pull remembers each unit's Crowdin string id (matched by path and key),
// replaces them on the next pull, and drops them with the project.
func TestCrowdinStringIDs(t *testing.T) {
	ctx, st, p, runner := setup(t)
	files := []RemoteFile{{Path: "a.xlf", Units: []RemoteUnit{
		{Key: "hello", Source: "Hello", RemoteID: 11},
		{Key: "bye", Source: "Bye", RemoteID: 12},
	}}}
	if _, err := ImportFiles(ctx, st, runner, p.ID, files, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCrowdinIDs(ctx, p.ID, CrowdinIDs(files)); err != nil {
		t.Fatal(err)
	}
	hello, bye := unitByKey(t, ctx, st, p.ID, "hello"), unitByKey(t, ctx, st, p.ID, "bye")
	if id, ok, err := st.UnitByCrowdinID(ctx, p.ID, 11); err != nil || !ok || id != hello.ID {
		t.Errorf("by id 11 = %d %v %v, want %d", id, ok, err, hello.ID)
	}
	if _, ok, _ := st.UnitByCrowdinID(ctx, p.ID, 99); ok {
		t.Error("an unknown id matched")
	}
	if _, ok, _ := st.UnitByCrowdinID(ctx, p.ID+1, 11); ok {
		t.Error("an id matched in another project")
	}
	all, err := st.CrowdinIDs(ctx, p.ID)
	if err != nil || len(all) != 2 || all[bye.ID] != 12 {
		t.Errorf("all ids = %v %v", all, err)
	}

	// The next pull: bye is gone from Crowdin, hello got a new id. Old rows must not linger.
	files[0].Units = []RemoteUnit{{Key: "hello", Source: "Hello", RemoteID: 21}}
	if _, err := ImportFiles(ctx, st, runner, p.ID, files, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCrowdinIDs(ctx, p.ID, CrowdinIDs(files)); err != nil {
		t.Fatal(err)
	}
	all, _ = st.CrowdinIDs(ctx, p.ID)
	if len(all) != 1 || all[hello.ID] != 21 {
		t.Errorf("after re-pull = %v", all)
	}
	if err := st.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	st.R.QueryRowContext(ctx, "SELECT count(*) FROM unit_crowdin").Scan(&n)
	if n != 0 {
		t.Errorf("%d ids left after the project was deleted", n)
	}
}

// With TakeNewer, a remote translation that differs from a human one and is
// newer than its last edit replaces it (approved ones too), the old text goes
// to the history; an older or equal one, and a pull without the option, keep
// the local text.
func TestImportFilesTakeNewer(t *testing.T) {
	ctx, st, p, runner := setup(t)
	mk := func(at int64, tgt string) RemoteFile {
		return RemoteFile{Path: "a.xlf", Units: []RemoteUnit{
			{Key: "hello", Source: "Hello", Target: tgt, HasTarget: true, State: model.Translated, At: at},
		}}
	}
	if _, err := ImportFiles(ctx, st, runner, p.ID, []RemoteFile{mk(0, "Прывітанне")}, nil, nil); err != nil {
		t.Fatal(err)
	}
	// A human edit here, and approval.
	own := "Вітаю"
	id := unitByKey(t, ctx, st, p.ID, "hello").ID
	if _, err := st.SaveUnit(ctx, id, store.Save{Target: &own, State: model.Approved, Origin: "edit"}, runner); err != nil {
		t.Fatal(err)
	}
	pull := func(opt RemoteOptions, f RemoteFile) Stats {
		t.Helper()
		s, err := ImportFilesOpt(ctx, st, runner, p.ID, []RemoteFile{f}, opt, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	text := func() string { return model.Plain(unitByKey(t, ctx, st, p.ID, "hello").Target) }
	future := time.Now().Unix() + 3600

	// Not asked for: the local text stays whatever the timestamp.
	if s := pull(RemoteOptions{}, mk(future, "Ад Crowdin")); text() != "Вітаю" || s.Newer != 0 {
		t.Fatalf("without the option: %q %+v", text(), s)
	}
	// Asked for, but Crowdin's is older (or unknown): kept.
	for _, at := range []int64{0, 1} {
		if s := pull(RemoteOptions{TakeNewer: true}, mk(at, "Ад Crowdin")); text() != "Вітаю" || s.Newer != 0 {
			t.Fatalf("at=%d: %q %+v", at, text(), s)
		}
	}
	// Asked for, newer and different: taken, even over approved; old text in history.
	s := pull(RemoteOptions{TakeNewer: true}, mk(future, "Ад Crowdin"))
	u := unitByKey(t, ctx, st, p.ID, "hello")
	if model.Plain(u.Target) != "Ад Crowdin" || u.State != model.Translated || s.Newer != 1 {
		t.Fatalf("newer: %q state %v %+v", model.Plain(u.Target), u.State, s)
	}
	found := false
	for _, h := range u.History {
		if h.Target != nil && *h.Target == "Вітаю" {
			found = true
		}
	}
	if !found {
		t.Errorf("the replaced text is not in the history: %+v", u.History)
	}
	// Same text again, newer stamp: nothing to do.
	if s := pull(RemoteOptions{TakeNewer: true}, mk(future+10, "Ад Crowdin")); s.Newer != 0 || s.Updated != 0 {
		t.Errorf("identical text counted: %+v", s)
	}
}
