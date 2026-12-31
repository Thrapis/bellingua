package crowdin

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Thrapis/bellingua/internal/importer"
	"github.com/Thrapis/bellingua/internal/model"
)

// Snapshot is what a pull read from Crowdin, ready for importer.ImportFiles.
type Snapshot struct {
	Project Project
	Lang    string // the target language pulled
	Files   []importer.RemoteFile
	Strings int // strings read
	Plural  int // plural strings left out (not supported yet)
	Hidden  int // strings flagged hidden in Crowdin (left out)
	Missing int // strings whose file is unknown (left out)
	Refs    []RefSnapshot
}

// RefSnapshot is a reference language read next to the main one: the same
// files and keys, with that language's translations. Files without a text in
// the language are left out.
type RefSnapshot struct {
	Lang  string
	Files []importer.RemoteFile
}

// Pull reads a project's files, strings, and the translations and approvals
// into one target language. lang may be empty when the project has exactly one.
func (c *Client) Pull(ctx context.Context, remoteID int64, lang string, progress func(step string, done, total int)) (Snapshot, error) {
	return c.PullWith(ctx, remoteID, lang, nil, progress)
}

// PullWith is Pull plus reference languages: other target languages of the
// project whose translations are read too. The main language and repeats are
// dropped from refs.
func (c *Client) PullWith(ctx context.Context, remoteID int64, lang string, refs []string, progress func(step string, done, total int)) (Snapshot, error) {
	say := func(s string) {
		if progress != nil {
			progress(s, 0, 0)
		}
	}
	var snap Snapshot
	say("project")
	proj, err := c.GetProject(ctx, remoteID)
	if err != nil {
		return snap, err
	}
	snap.Project = proj
	if lang == "" {
		if len(proj.TargetLangs) != 1 {
			return snap, fmt.Errorf("crowdin: project %s has %d target languages (%v); choose one", proj.Name, len(proj.TargetLangs), proj.TargetLangs)
		}
		lang = proj.TargetLangs[0]
	}
	snap.Lang = lang

	// Totals for the progress bar; unknown (0) when the token lacks the scope.
	stat, _ := c.LanguageStat(ctx, remoteID, lang)
	stat = c.withHint(stat)
	page := func(step string, total int) func(int) {
		return func(n int) {
			if progress != nil {
				if total <= 0 {
					progress(step, n, 0) // size unknown: no bar, just the count
					return
				}
				progress(step, n, max(total, n))
			}
		}
	}
	say("files")
	files, err := c.Files(ctx, remoteID)
	if err != nil {
		return snap, err
	}
	c.Page = page("strings", stat.Strings)
	say("strings")
	strs, err := c.Strings(ctx, remoteID)
	if err != nil {
		return snap, err
	}
	c.Page = page("translations", stat.Translated)
	say("translations")
	tr, err := c.TranslationsAt(ctx, remoteID, lang)
	if err != nil {
		return snap, err
	}
	c.Page = page("approvals", stat.Approved)
	say("approvals")
	ap, err := c.Approved(ctx, remoteID, lang)
	if err != nil {
		return snap, err
	}

	type langData struct {
		lang string
		tr   map[int64]string
		ap   map[int64]bool
	}
	var more []langData
	seenLang := map[string]bool{strings.ToLower(lang): true}
	for _, rl := range refs {
		if rl = strings.TrimSpace(rl); rl == "" || seenLang[strings.ToLower(rl)] {
			continue
		}
		seenLang[strings.ToLower(rl)] = true
		rstat, _ := c.LanguageStat(ctx, remoteID, rl)
		rstat = c.withHint(rstat)
		c.Page = page("translations "+rl, rstat.Translated)
		say("translations " + rl)
		rtr, err := c.Translations(ctx, remoteID, rl)
		if err != nil {
			return snap, err
		}
		c.Page = page("approvals "+rl, rstat.Approved)
		say("approvals " + rl)
		rap, err := c.Approved(ctx, remoteID, rl)
		if err != nil {
			return snap, err
		}
		more = append(more, langData{rl, rtr, rap})
	}

	c.Page = nil
	refFiles := make([][]importer.RemoteFile, len(more))
	byFile := map[int64][]String{}
	for _, s := range strs {
		snap.Strings++
		if s.Hidden {
			snap.Hidden++
			continue
		}
		if s.Plural {
			snap.Plural++
			continue
		}
		byFile[s.FileID] = append(byFile[s.FileID], s)
	}
	for _, f := range files {
		list := byFile[f.ID]
		delete(byFile, f.ID)
		if len(list) == 0 {
			continue
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		rf := importer.RemoteFile{Path: f.Path, Units: make([]importer.RemoteUnit, 0, len(list))}
		rfs := make([]importer.RemoteFile, len(more))
		for i := range rfs {
			rfs[i].Path = f.Path
		}
		seen := map[string]bool{}
		for _, s := range list {
			key := s.Identifier
			if key == "" || seen[key] {
				// No identifier, or one shared by two strings: the string id is
				// unique and stable, so a re-pull finds the same unit again.
				key += "#" + strconv.FormatInt(s.ID, 10)
				key = trimHash(key)
			}
			seen[key] = true
			u := importer.RemoteUnit{Key: key, Context: s.Context, Source: s.Text, RemoteID: s.ID}
			if t, ok := tr[s.ID]; ok && t.Text != "" {
				u.Target, u.HasTarget, u.State, u.At = t.Text, true, model.Translated, t.At
				if ap[s.ID] {
					u.State = model.Approved
				}
			}
			rf.Units = append(rf.Units, u)
			for i, m := range more {
				if t := m.tr[s.ID]; t != "" {
					ru := importer.RemoteUnit{Key: key, Source: s.Text, Target: t, HasTarget: true, State: model.Translated}
					if m.ap[s.ID] {
						ru.State = model.Approved
					}
					rfs[i].Units = append(rfs[i].Units, ru)
				}
			}
		}
		snap.Files = append(snap.Files, rf)
		for i := range more {
			if len(rfs[i].Units) > 0 {
				refFiles[i] = append(refFiles[i], rfs[i])
			}
		}
	}
	for i, m := range more {
		snap.Refs = append(snap.Refs, RefSnapshot{Lang: m.lang, Files: refFiles[i]})
	}
	for _, rest := range byFile {
		snap.Missing += len(rest)
	}
	return snap, nil
}

// trimHash turns "#12" (an empty identifier) into "id:12".
func trimHash(k string) string {
	if len(k) > 0 && k[0] == '#' {
		return "id:" + k[1:]
	}
	return k
}

// withHint fills the totals Crowdin left at zero from Client.Hint.
func (c *Client) withHint(s Stat) Stat {
	if s.Strings == 0 {
		s.Strings = c.Hint.Strings
	}
	if s.Translated == 0 {
		s.Translated = c.Hint.Translated
	}
	if s.Approved == 0 {
		s.Approved = c.Hint.Approved
	}
	return s
}
