package crowdin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// PushResult is what Push did on Crowdin.
type PushResult struct {
	TranslationID int64 // the Crowdin translation that now holds the text
	Added         bool  // false: Crowdin held the identical text already
	Edited        bool  // replaced the existing translation in place
	Approved      bool  // the translation is approved on Crowdin (asked for, and done or found)
}

// Push makes text a translation of one string into lang: the only write
// bellingua does to Crowdin (scope Translations: read and write). A text the
// string already has is reused, not added twice. With approve the
// translation is approved too, unless it is already (proofreader rights).
func (c *Client) Push(ctx context.Context, project, stringID int64, lang, text string, approve bool) (PushResult, error) {
	var res PushResult
	p := fmt.Sprintf("/projects/%d", project)
	q := url.Values{"stringId": {strconv.FormatInt(stringID, 10)}, "languageId": {lang}}
	err := c.list(ctx, p+"/translations", q, func(raw json.RawMessage) error {
		var t struct {
			ID   int64  `json:"id"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &t); err != nil {
			return err
		}
		if res.TranslationID == 0 && t.Text == text {
			res.TranslationID = t.ID
		}
		return nil
	})
	if err != nil {
		return PushResult{}, err
	}
	if res.TranslationID == 0 {
		body, err := c.do(ctx, http.MethodPost, c.base()+p+"/translations",
			map[string]any{"stringId": stringID, "languageId": lang, "text": text})
		if err != nil {
			return res, err
		}
		var out struct {
			Data struct {
				ID int64 `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &out); err != nil || out.Data.ID == 0 {
			return res, fmt.Errorf("crowdin: add translation: unexpected answer %.200s", body)
		}
		res.TranslationID, res.Added = out.Data.ID, true
	}
	if !approve {
		return res, nil
	}
	res.Approved, err = c.approveTranslation(ctx, p, res.TranslationID)
	return res, err
}

func (c *Client) approveTranslation(ctx context.Context, projectPath string, id int64) (bool, error) {
	found, err := c.translationApproved(ctx, projectPath, id)
	if err != nil || found {
		return found, err
	}
	_, err = c.do(ctx, http.MethodPost, c.base()+projectPath+"/approvals", map[string]any{"translationId": id})
	return err == nil, err
}

func (c *Client) translationApproved(ctx context.Context, projectPath string, id int64) (bool, error) {
	found := false
	err := c.list(ctx, projectPath+"/approvals", url.Values{"translationId": {strconv.FormatInt(id, 10)}}, func(raw json.RawMessage) error {
		var a struct {
			TranslationID int64 `json:"translationId"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		found = found || a.TranslationID == id
		return nil
	})
	return found, err
}

// EditTranslation uses Crowdin's batch replace operation on the given
// translation. It never falls back to adding or deleting a suggestion.
func (c *Client) EditTranslation(ctx context.Context, project, id int64, text string, approve bool) (PushResult, error) {
	p := fmt.Sprintf("/projects/%d", project)
	_, err := c.do(ctx, http.MethodPatch, c.base()+p+"/translations", []map[string]any{{
		"op": "replace", "path": fmt.Sprintf("/%d", id), "value": map[string]string{"text": text},
	}})
	if err != nil {
		return PushResult{}, err
	}
	res := PushResult{TranslationID: id, Edited: true}
	if approve {
		res.Approved, err = c.approveTranslation(ctx, p, id)
	}
	return res, err
}

type CurrentTranslation struct {
	Translation
	ID       int64
	Username string
}

// Current is the translation Crowdin holds now for one string, as a pull would
// read it. Approval is checked against that exact translation, not the string.
func (c *Client) Current(ctx context.Context, project, stringID int64, lang string) (tr CurrentTranslation, approved, ok bool, err error) {
	sid := strconv.FormatInt(stringID, 10)
	p := fmt.Sprintf("/projects/%d", project)
	path := p + "/languages/" + url.PathEscape(lang) + "/translations"
	err = c.list(ctx, path, url.Values{"stringIds": {sid}}, func(raw json.RawMessage) error {
		var t struct {
			StringID      int64           `json:"stringId"`
			TranslationID int64           `json:"translationId"`
			Text          json.RawMessage `json:"text"`
			CreatedAt     string          `json:"createdAt"`
			User          struct {
				Username string `json:"username"`
			} `json:"user"`
		}
		if err := json.Unmarshal(raw, &t); err != nil {
			return err
		}
		if text, isPlain := plainText(t.Text); isPlain && t.StringID == stringID && !ok {
			tr, ok = CurrentTranslation{Translation: Translation{Text: text}, ID: t.TranslationID, Username: t.User.Username}, true
			if at, err := time.Parse(time.RFC3339, t.CreatedAt); err == nil {
				tr.At = at.Unix()
			}
		}
		return nil
	})
	if err != nil || tr.ID == 0 {
		return tr, false, ok, err
	}
	approved, err = c.translationApproved(ctx, p, tr.ID)
	return tr, approved, ok, err
}
