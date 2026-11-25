package api

import (
	"context"
	"net/http"
	"time"

	"github.com/Thrapis/bellingua/internal/model"
	"github.com/Thrapis/bellingua/internal/store"
)

// Pushing one unit's saved translation to Crowdin from the editor: the only
// write bellingua makes to Crowdin. The text is the unit's saved target, never
// an unsaved draft; an approved unit is approved on Crowdin too.

// unitCrowdin is what the editor needs to offer "Push to Crowdin" for a unit.
type unitCrowdin struct {
	Linked      bool                 `json:"linked"`      // the unit's project is linked to Crowdin
	StringID    int64                `json:"stringId"`    // 0: not pulled from Crowdin (or before migration 12)
	ConfirmPush bool                 `json:"confirmPush"` // ask "Are you sure?" first (settings)
	Pushed      *store.CrowdinPush   `json:"pushed"`      // the last push, or null
	Current     bool                 `json:"current"`     // Crowdin got exactly the saved text (and approval)
	Result      *crowdinPushedResult `json:"result,omitempty"`
}

type crowdinPushedResult struct {
	Added    bool `json:"added"`    // false: Crowdin held the identical text already
	Approved bool `json:"approved"` // approved on Crowdin
}

func (s *Server) unitCrowdinView(ctx context.Context, u *store.Unit) (unitCrowdin, store.Link, error) {
	out := unitCrowdin{ConfirmPush: s.config().Crowdin.AskBeforePush()}
	l, err := s.st.Link(ctx, u.ProjectID, store.LinkCrowdin)
	switch err {
	case nil:
		out.Linked = true
	case store.ErrNotFound:
		return out, l, nil
	default:
		return out, l, err
	}
	sid, _, err := s.st.CrowdinStringID(ctx, u.ID)
	if err != nil {
		return out, l, err
	}
	out.StringID = sid
	p, ok, err := s.st.CrowdinPushOf(ctx, u.ID)
	if err != nil || !ok {
		return out, l, err
	}
	out.Pushed = &p
	out.Current = u.Target != nil && p.StringID == sid && p.Target == model.Plain(u.Target) &&
		(u.State != model.Approved || p.Approved)
	return out, l, nil
}

func (s *Server) getUnitCrowdin(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	u, err := s.st.Unit(r.Context(), id, false)
	if err != nil {
		return err
	}
	out, _, err := s.unitCrowdinView(r.Context(), u)
	if err != nil {
		return err
	}
	return ok(w, out)
}

func (s *Server) pushUnitCrowdin(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	u, err := s.st.Unit(ctx, id, false)
	if err != nil {
		return err
	}
	view, l, err := s.unitCrowdinView(ctx, u)
	if err != nil {
		return err
	}
	switch {
	case !view.Linked:
		return badRequest("this project is not linked to a Crowdin project")
	case view.StringID == 0:
		return badRequest("this string has no Crowdin string id; pull the project from Crowdin first")
	case u.Target == nil:
		return badRequest("the string has no saved translation to push")
	}
	c, err := s.crowdinClient(l)
	if err != nil {
		return err
	}
	text, approve := model.Plain(u.Target), u.State == model.Approved
	res, err := c.Push(ctx, l.RemoteID, view.StringID, l.TargetLang, text, approve)
	if err != nil {
		return crowdinFail(err)
	}
	p := store.CrowdinPush{UnitID: u.ID, StringID: view.StringID, TranslationID: res.TranslationID,
		Target: text, Approved: res.Approved, At: time.Now().Unix()}
	if err := s.st.SetCrowdinPush(ctx, p); err != nil {
		return err
	}
	view.Pushed, view.Current = &p, true
	view.Result = &crowdinPushedResult{Added: res.Added, Approved: res.Approved}
	return ok(w, view)
}

// crowdinCurrent is the translation Crowdin holds now for a unit's string, for
// the editor's "Compare with Crowdin".
type crowdinCurrent struct {
	StringID int64  `json:"stringId"`
	Found    bool   `json:"found"`    // false: Crowdin has no translation for the string
	Text     string `json:"text"`     // Crowdin's text, codes inline
	Approved bool   `json:"approved"` // the string is approved on Crowdin
	At       int64  `json:"at"`       // when Crowdin made it (unix seconds), 0 = not given
}

func (s *Server) unitCrowdinCurrent(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	u, err := s.st.Unit(ctx, id, false)
	if err != nil {
		return err
	}
	view, l, err := s.unitCrowdinView(ctx, u)
	if err != nil {
		return err
	}
	switch {
	case !view.Linked:
		return badRequest("this project is not linked to a Crowdin project")
	case view.StringID == 0:
		return badRequest("this string has no Crowdin string id; pull the project from Crowdin first")
	}
	c, err := s.crowdinClient(l)
	if err != nil {
		return err
	}
	tr, approved, found, err := c.Current(ctx, l.RemoteID, view.StringID, l.TargetLang)
	if err != nil {
		return crowdinFail(err)
	}
	return ok(w, crowdinCurrent{StringID: view.StringID, Found: found, Text: tr.Text, Approved: approved, At: tr.At})
}
