package api

import (
	"context"
	"net/http"
	"time"

	"github.com/Thrapis/bellingua/internal/crowdin"
	"github.com/Thrapis/bellingua/internal/model"
	"github.com/Thrapis/bellingua/internal/store"
)

// Pushing one unit's saved translation to Crowdin from the editor: the only
// write bellingua makes to Crowdin. The text is the unit's saved target, never
// an unsaved draft. An optional request can select approval or in-place editing.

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
	Added         bool   `json:"added"`
	Edited        bool   `json:"edited"`
	Approved      bool   `json:"approved"`
	ApprovalError string `json:"approvalError,omitempty"` // text was sent, approval failed
}

type crowdinPushBody struct {
	Approve   *bool   `json:"approve"`   // nil preserves the local approval default
	SavedText *string `json:"savedText"` // the saved text shown in the comparison
	Edit      *struct {
		TranslationID int64  `json:"translationId"`
		Text          string `json:"text"`
		Approved      bool   `json:"approved"`
	} `json:"edit"`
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
	var body crowdinPushBody
	if r.Body != nil && r.Body != http.NoBody {
		if err := decode(r, &body); err != nil {
			return err
		}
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
	if body.SavedText != nil && text != *body.SavedText {
		return &httpError{code: http.StatusConflict, msg: "The saved translation changed. Open the comparison again."}
	}
	if body.Approve != nil {
		approve = *body.Approve
	}
	var res crowdin.PushResult
	if edit := body.Edit; edit != nil {
		if edit.TranslationID <= 0 || body.SavedText == nil {
			return badRequest("editing requires a compared Crowdin translation and saved text")
		}
		tr, approved, found, currentErr := c.Current(ctx, l.RemoteID, view.StringID, l.TargetLang)
		if currentErr != nil {
			return crowdinFail(currentErr)
		}
		if !found || tr.ID != edit.TranslationID || tr.Text != edit.Text || approved != edit.Approved {
			return &httpError{code: http.StatusConflict, msg: "The current Crowdin translation changed. Open the comparison again."}
		}
		res, err = c.EditTranslation(ctx, l.RemoteID, tr.ID, text, approve)
	} else {
		res, err = c.Push(ctx, l.RemoteID, view.StringID, l.TargetLang, text, approve)
	}
	if err != nil && res.TranslationID == 0 {
		return crowdinFail(err)
	}
	return s.recordCrowdinPush(w, ctx, u, view, text, res, err)
}

func (s *Server) recordCrowdinPush(w http.ResponseWriter, ctx context.Context, u *store.Unit, view unitCrowdin, text string, res crowdin.PushResult, approvalErr error) error {
	p := store.CrowdinPush{UnitID: u.ID, StringID: view.StringID, TranslationID: res.TranslationID,
		Target: text, Approved: res.Approved, At: time.Now().Unix()}
	if err := s.st.SetCrowdinPush(ctx, p); err != nil {
		return err
	}
	view.Pushed = &p
	view.Current = u.State != model.Approved || p.Approved
	view.Result = &crowdinPushedResult{Added: res.Added, Edited: res.Edited, Approved: res.Approved}
	if approvalErr != nil {
		view.Result.ApprovalError = approvalErr.Error()
	}
	return ok(w, view)
}

// crowdinCurrent is the translation Crowdin holds now for a unit's string, for
// the editor's "Compare with Crowdin".
type crowdinCurrent struct {
	StringID      int64  `json:"stringId"`
	Found         bool   `json:"found"`
	TranslationID int64  `json:"translationId"`
	Text          string `json:"text"`
	Username      string `json:"username"`
	Approved      bool   `json:"approved"`
	At            int64  `json:"at"`         // unix seconds, 0 = not given
	CanApprove    *bool  `json:"canApprove"` // null when Crowdin could not verify the role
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
	out := crowdinCurrent{StringID: view.StringID, Found: found, TranslationID: tr.ID,
		Text: tr.Text, Username: tr.Username, Approved: approved, At: tr.At}
	roleCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if canApprove, err := c.CanApprove(roleCtx, l.RemoteID, l.TargetLang); err == nil {
		out.CanApprove = &canApprove
	}
	return ok(w, out)
}
