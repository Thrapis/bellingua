package crowdin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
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
