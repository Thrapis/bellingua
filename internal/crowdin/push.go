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
		return res, err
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
	found := false
	err = c.list(ctx, p+"/approvals", url.Values{"translationId": {strconv.FormatInt(res.TranslationID, 10)}}, func(json.RawMessage) error {
		found = true
		return nil
	})
	if err != nil {
		return res, err
	}
	if !found {
		if _, err := c.do(ctx, http.MethodPost, c.base()+p+"/approvals", map[string]any{"translationId": res.TranslationID}); err != nil {
			return res, err
		}
	}
	res.Approved = true
	return res, nil
}

// Current is the translation Crowdin holds now for one string, as a pull would
// read it: the language translations list filtered to that string, approved
// when the string has an approval in lang. ok is false when it has no
// translation (or only a plural one).
func (c *Client) Current(ctx context.Context, project, stringID int64, lang string) (tr Translation, approved, ok bool, err error) {
	sid := strconv.FormatInt(stringID, 10)
	path := fmt.Sprintf("/projects/%d/languages/%s/translations", project, url.PathEscape(lang))
	err = c.list(ctx, path, url.Values{"stringIds": {sid}}, func(raw json.RawMessage) error {
		var t struct {
			StringID  int64           `json:"stringId"`
			Text      json.RawMessage `json:"text"`
			CreatedAt string          `json:"createdAt"`
		}
		if err := json.Unmarshal(raw, &t); err != nil {
			return err
		}
		if text, isPlain := plainText(t.Text); isPlain && t.StringID == stringID && !ok {
			tr, ok = Translation{Text: text}, true
			if at, err := time.Parse(time.RFC3339, t.CreatedAt); err == nil {
				tr.At = at.Unix()
			}
		}
		return nil
	})
	if err != nil || !ok {
		return tr, false, ok, err
	}
	err = c.list(ctx, fmt.Sprintf("/projects/%d/approvals", project), url.Values{"stringId": {sid}, "languageId": {lang}}, func(raw json.RawMessage) error {
		var a struct {
			StringID int64 `json:"stringId"`
		}
		if json.Unmarshal(raw, &a) == nil && (a.StringID == stringID || a.StringID == 0) {
			approved = true
		}
		return nil
	})
	return tr, approved, ok, err
}
