// Package crowdin is a small client of Crowdin's REST API v2: just
// what pulling a project into bellingua needs (project, files, strings,
// translations, approvals), plus Push, its one write (one translation, and
// its approval). Pulling needs only read scopes; Push needs Translations write.
package crowdin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultBase is crowdin.com; Crowdin Enterprise uses
// https://{organization}.api.crowdin.com/api/v2.
const DefaultBase = "https://api.crowdin.com/api/v2"

const pageSize = 500

// Client talks to one Crowdin API.
type Client struct {
	Base  string // API root including /api/v2; DefaultBase when empty
	Token string // personal access token (read-only scopes are enough)
	HTTP  *http.Client
	// Page, when set, is told the running item count after each page of a list.
	Page func(items int)

	// Hint stands in for the totals Crowdin did not give (no progress scope):
	// what an earlier pull left in bellingua, good enough for a progress bar.
	Hint Stat
	// Sleep waits out a 429; tests replace it.
	Sleep func(context.Context, time.Duration) error
}

func (c *Client) base() string {
	if c.Base == "" {
		return DefaultBase
	}
	return strings.TrimRight(c.Base, "/")
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Error is a non-2xx answer.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	switch e.Status {
	case http.StatusUnauthorized:
		return "crowdin: the token was refused (401); check it and that it is for this organization"
	case http.StatusForbidden:
		return "crowdin: the token lacks a scope or access to this project (403): " + e.Message
	case http.StatusNotFound:
		return "crowdin: not found (404): " + e.Message
	}
	return fmt.Sprintf("crowdin: HTTP %d: %s", e.Status, e.Message)
}

// get fetches one URL, retrying a rate-limited (429) call a few times.
func (c *Client) get(ctx context.Context, u string) ([]byte, error) {
	return c.do(ctx, http.MethodGet, u, nil)
}

// do sends one request (a JSON body when body is not nil), retrying a
// rate-limited (429) call a few times.
func (c *Client) do(ctx context.Context, method, u string, body any) ([]byte, error) {
	if c.Token == "" {
		return nil, fmt.Errorf("crowdin: no token (set crowdin.token in the config or $%s)", TokenEnv)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Minute}
	}
	wait := c.Sleep
	if wait == nil {
		wait = sleep
	}
	for attempt := 0; ; attempt++ {
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, fmt.Errorf("crowdin: %w", err)
		}
		out, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("crowdin: %w", err)
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 5 {
			d := 2 * time.Second << attempt
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
				d = time.Duration(s) * time.Second
			}
			if err := wait(ctx, d); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode/100 != 2 {
			msg := errorMessage(out)
			if len(msg) > 300 {
				msg = msg[:300]
			}
			return nil, &Error{Status: resp.StatusCode, Message: msg}
		}
		return out, nil
	}
}

// errorMessage reads Crowdin's error answer: {"error":{"message"}}, or the
// validation form {"errors":[{"error":{"key","errors":[{"code","message"}]}}]}.
func errorMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Errors []struct {
			Error struct {
				Key    string `json:"key"`
				Errors []struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"errors"`
			} `json:"error"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &e) != nil {
		return strings.TrimSpace(string(body))
	}
	if e.Error.Message != "" {
		return e.Error.Message
	}
	var msgs []string
	for _, x := range e.Errors {
		for _, y := range x.Error.Errors {
			m := y.Message
			if m == "" {
				m = y.Code
			}
			if x.Error.Key != "" {
				m = x.Error.Key + ": " + m
			}
			msgs = append(msgs, m)
		}
	}
	if len(msgs) > 0 {
		return strings.Join(msgs, "; ")
	}
	return strings.TrimSpace(string(body))
}

// list walks every page of a collection, calling fn on each item's "data".
func (c *Client) list(ctx context.Context, path string, q url.Values, fn func(json.RawMessage) error) error {
	total := 0
	for offset := 0; ; offset += pageSize {
		v := url.Values{}
		for k, s := range q {
			v[k] = s
		}
		v.Set("limit", strconv.Itoa(pageSize))
		v.Set("offset", strconv.Itoa(offset))
		body, err := c.get(ctx, c.base()+path+"?"+v.Encode())
		if err != nil {
			return err
		}
		var page struct {
			Data []struct {
				Data json.RawMessage `json:"data"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("crowdin: %s: %w", path, err)
		}
		for _, it := range page.Data {
			if err := fn(it.Data); err != nil {
				return err
			}
		}
		total += len(page.Data)
		if c.Page != nil {
			c.Page(total)
		}
		if len(page.Data) < pageSize {
			return nil
		}
	}
}

// TokenEnv is the environment variable read when the config has no token.
const TokenEnv = "BELLINGUA_CROWDIN_TOKEN"

// Project is the part of a Crowdin project bellingua keeps.
type Project struct {
	ID          int64
	Name        string
	Identifier  string // the slug in editor URLs
	SourceLang  string
	TargetLangs []string
}

// GetProject reads one project.
func (c *Client) GetProject(ctx context.Context, id int64) (Project, error) {
	body, err := c.get(ctx, fmt.Sprintf("%s/projects/%d", c.base(), id))
	if err != nil {
		return Project{}, err
	}
	var r struct {
		Data struct {
			ID               int64    `json:"id"`
			Name             string   `json:"name"`
			Identifier       string   `json:"identifier"`
			SourceLanguageID string   `json:"sourceLanguageId"`
			TargetLanguageID []string `json:"targetLanguageIds"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return Project{}, fmt.Errorf("crowdin: project: %w", err)
	}
	d := r.Data
	return Project{ID: id, Name: d.Name, Identifier: d.Identifier, SourceLang: d.SourceLanguageID, TargetLangs: d.TargetLanguageID}, nil
}

// File is a source file; Path has no leading slash.
type File struct {
	ID   int64
	Path string
}

// Files lists every source file of the project.
func (c *Client) Files(ctx context.Context, project int64) ([]File, error) {
	var out []File
	err := c.list(ctx, fmt.Sprintf("/projects/%d/files", project), nil, func(raw json.RawMessage) error {
		var f struct {
			ID   int64  `json:"id"`
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return err
		}
		out = append(out, File{ID: f.ID, Path: strings.TrimPrefix(f.Path, "/")})
		return nil
	})
	return out, err
}

// String is a source string. Plural strings have no Text.
type String struct {
	ID         int64
	FileID     int64
	Identifier string
	Text       string
	Context    string
	Plural     bool
	Hidden     bool // flagged hidden in Crowdin
}

// plainText returns the string a "text" field holds, or false for a plural
// object or null.
func plainText(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	return "", false
}

// Strings lists every source string of the project.
func (c *Client) Strings(ctx context.Context, project int64) ([]String, error) {
	var out []String
	err := c.list(ctx, fmt.Sprintf("/projects/%d/strings", project), nil, func(raw json.RawMessage) error {
		var s struct {
			ID         int64           `json:"id"`
			FileID     int64           `json:"fileId"`
			Identifier string          `json:"identifier"`
			Text       json.RawMessage `json:"text"`
			Context    string          `json:"context"`
			IsHidden   bool            `json:"isHidden"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		text, ok := plainText(s.Text)
		out = append(out, String{ID: s.ID, FileID: s.FileID, Identifier: s.Identifier, Text: text, Context: s.Context, Plural: !ok, Hidden: s.IsHidden})
		return nil
	})
	return out, err
}

// Translation is a string's current translation into one language.
type Translation struct {
	Text string
	At   int64 // when Crowdin made it (unix seconds), 0 = not given
}

// Translations maps string id to the current translation into lang. Plural
// translations are left out.
func (c *Client) Translations(ctx context.Context, project int64, lang string) (map[int64]string, error) {
	all, err := c.TranslationsAt(ctx, project, lang)
	out := make(map[int64]string, len(all))
	for id, t := range all {
		out[id] = t.Text
	}
	return out, err
}

// TranslationsAt is Translations with the time each translation was made.
func (c *Client) TranslationsAt(ctx context.Context, project int64, lang string) (map[int64]Translation, error) {
	out := map[int64]Translation{}
	err := c.list(ctx, fmt.Sprintf("/projects/%d/languages/%s/translations", project, url.PathEscape(lang)), nil, func(raw json.RawMessage) error {
		var t struct {
			StringID  int64           `json:"stringId"`
			Text      json.RawMessage `json:"text"`
			CreatedAt string          `json:"createdAt"`
		}
		if err := json.Unmarshal(raw, &t); err != nil {
			return err
		}
		if text, ok := plainText(t.Text); ok {
			tr := Translation{Text: text}
			if at, err := time.Parse(time.RFC3339, t.CreatedAt); err == nil {
				tr.At = at.Unix()
			}
			out[t.StringID] = tr
		}
		return nil
	})
	return out, err
}

// Approved is the set of string ids that have an approved translation into lang.
func (c *Client) Approved(ctx context.Context, project int64, lang string) (map[int64]bool, error) {
	out := map[int64]bool{}
	err := c.list(ctx, fmt.Sprintf("/projects/%d/approvals", project), url.Values{"languageId": {lang}}, func(raw json.RawMessage) error {
		var a struct {
			StringID int64 `json:"stringId"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		out[a.StringID] = true
		return nil
	})
	return out, err
}

var orgRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// BaseForOrg turns a Crowdin Enterprise organization into its API root ("" is
// crowdin.com). The host is never taken from user input, so a token can only
// be sent to crowdin.com or to {organization}.api.crowdin.com.
func BaseForOrg(org string) (string, error) {
	org = strings.ToLower(strings.TrimSpace(org))
	if org == "" {
		return "", nil
	}
	if !orgRe.MatchString(org) {
		return "", fmt.Errorf("organization %q is not a valid Crowdin Enterprise domain name", org)
	}
	return "https://" + org + ".api.crowdin.com/api/v2", nil
}

// Stat is Crowdin's own tally of a language: strings (phrases) in total,
// translated and approved. It is only an estimate for progress bars.
type Stat struct{ Strings, Translated, Approved int }

// LanguageStat reads the project's progress for one language. It needs the
// extra read scope "Project status: progress", so callers treat a failure as
// "total unknown", never as a failed pull.
func (c *Client) LanguageStat(ctx context.Context, project int64, lang string) (Stat, error) {
	var st Stat
	err := c.list(ctx, fmt.Sprintf("/projects/%d/languages/progress", project), url.Values{"languageIds": {lang}}, func(raw json.RawMessage) error {
		var p struct {
			LanguageID string `json:"languageId"`
			Phrases    struct {
				Total, Translated, Approved int
			} `json:"phrases"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		if p.LanguageID == lang {
			st = Stat{p.Phrases.Total, p.Phrases.Translated, p.Phrases.Approved}
		}
		return nil
	})
	return st, err
}
