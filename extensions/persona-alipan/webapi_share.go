package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Native share endpoints (web protocol, api.aliyundrive.com).

type shareCreateResp struct {
	ShareID    string `json:"share_id"`
	ShareURL   string `json:"share_url"`
	SharePwd   string `json:"share_pwd"`
	ShareName  string `json:"share_name"`
	Expiration string `json:"expiration"`
	Status     string `json:"status"`
}

// createPrivatePermanentShare creates a password-protected share with no
// expiration. expiration is omitted => permanent.
func (c *webClient) createPrivatePermanentShare(ctx context.Context, driveID string, fileIDs []string, pwd string) (*shareCreateResp, error) {
	if len(fileIDs) == 0 {
		return nil, fmt.Errorf("share requires at least one file/folder id")
	}
	if driveID == "" {
		rec, err := c.token(ctx)
		if err != nil {
			return nil, err
		}
		driveID = rec.workDrive()
	}
	payload := map[string]any{
		"drive_id":     driveID,
		"file_id_list": fileIDs,
		"share_pwd":    pwd, // 4 chars; empty => server generates? We always pass a code.
		"expiration":   "",  // permanent
	}
	raw, _, err := c.do(ctx, c.base()+"/adrive/v2/share_link/create", payload)
	if err != nil {
		return nil, err
	}
	var r shareCreateResp
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	// Normalize the host to the public alipan.com form.
	r.ShareURL = normalizeShareURL(r.ShareURL)
	return &r, nil
}

type shareListItem struct {
	ShareID    string `json:"share_id"`
	ShareURL   string `json:"share_url"`
	SharePwd   string `json:"share_pwd"`
	ShareName  string `json:"share_name"`
	Expiration string `json:"expiration"`
	Status     string `json:"status"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

type shareListResp struct {
	Items      []shareListItem `json:"items"`
	NextMarker string          `json:"next_marker"`
}

func (c *webClient) listShares(ctx context.Context, userID string) ([]shareListItem, error) {
	if userID == "" {
		if rec, err := c.token(ctx); err == nil {
			userID = rec.UserID
		}
	}
	var out []shareListItem
	marker := ""
	for page := 0; page < 20; page++ {
		payload := map[string]any{
			"category":         "file,album",
			"creator":          userID,
			"include_canceled": false,
			"order_by":         "created_at",
			"order_direction":  "DESC",
			"limit":            100,
			"marker":           marker,
		}
		raw, _, err := c.do(ctx, c.base()+"/adrive/v3/share_link/list", payload)
		if err != nil {
			return nil, err
		}
		var resp shareListResp
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, err
		}
		for i := range resp.Items {
			resp.Items[i].ShareURL = normalizeShareURL(resp.Items[i].ShareURL)
		}
		out = append(out, resp.Items...)
		if resp.NextMarker == "" {
			break
		}
		marker = resp.NextMarker
	}
	return out, nil
}

func normalizeShareURL(u string) string {
	if u == "" {
		return u
	}
	return replaceHost(u, "https://www.aliyundrive.com", "https://www.alipan.com")
}

// shareClientGateMarkers identify Alibaba's server-side "upgrade your client"
// block on share_link/create. Live testing (2026-12) showed this gate is
// independent of token scope, secp256k1 session, device/cna cookie binding
// and HTTP fingerprint; the same token passes list/check_available.
var shareClientGateMarkers = []string{
	"请升级至最新版本",
	"请升级到最新版本",
	"please upgrade to the latest version",
}

func isShareClientGate(msg string) bool {
	low := strings.ToLower(msg)
	for _, m := range shareClientGateMarkers {
		if strings.Contains(low, strings.ToLower(m)) {
			return true
		}
	}
	// The gateway envelope uses code Forbidden with this display_message;
	// match the combination so a generic 403 is not mislabeled.
	return strings.Contains(msg, `"code":"Forbidden"`) && strings.Contains(msg, "版本")
}

// jsonUnmarshal is a small indirection for testability/consistency.
func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

var _ = time.Now
