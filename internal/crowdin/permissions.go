package crowdin

import (
	"context"
	"encoding/json"
	"fmt"
)

// CanApprove checks the token owner's project role for the target language.
// The caller can still compare and push when the token lacks Members read scope.
func (c *Client) CanApprove(ctx context.Context, project int64, lang string) (bool, error) {
	var user struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	body, err := c.get(ctx, c.base()+"/user")
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(body, &user); err != nil {
		return false, err
	}
	if user.Data.ID == 0 {
		return false, fmt.Errorf("crowdin: current user has no id")
	}

	var member struct {
		Data struct {
			Role        string            `json:"role"`
			Permissions map[string]string `json:"permissions"`
			Roles       []struct {
				Name        string `json:"name"`
				Permissions struct {
					AllLanguages    bool            `json:"allLanguages"`
					LanguagesAccess json.RawMessage `json:"languagesAccess"`
				} `json:"permissions"`
			} `json:"roles"`
		} `json:"data"`
	}
	body, err = c.get(ctx, fmt.Sprintf("%s/projects/%d/members/%d", c.base(), project, user.Data.ID))
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(body, &member); err != nil {
		return false, err
	}
	switch member.Data.Role {
	case "owner", "manager":
		return true, nil
	case "blocked":
		return false, nil
	}
	for _, role := range member.Data.Roles {
		switch role.Name {
		case "owner", "manager":
			return true, nil
		case "proofreader", "language_coordinator":
			if role.Permissions.AllLanguages {
				return true, nil
			}
			var access map[string]struct {
				AllContent bool `json:"allContent"`
			}
			if json.Unmarshal(role.Permissions.LanguagesAccess, &access) == nil && access[lang].AllContent {
				return true, nil
			}
		}
	}
	if len(member.Data.Roles) == 0 {
		return member.Data.Permissions[lang] == "proofreader" ||
			(member.Data.Role == "proofreader" && len(member.Data.Permissions) == 0), nil
	}
	return false, nil
}
