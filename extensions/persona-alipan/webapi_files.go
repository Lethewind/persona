package main

import (
	"context"
	"fmt"
	"strings"
)

// Native file/drive/share endpoints on api.aliyundrive.com. Shapes follow the
// public web protocol (same endpoints the web app calls).

type webUserInfo struct {
	UserID          string `json:"user_id"`
	NickName        string `json:"nick_name"`
	UserName        string `json:"user_name"`
	Avatar          string `json:"avatar"`
	DefaultDriveID  string `json:"default_drive_id"`
	ResourceDriveID string `json:"resource_drive_id"`
}

func (c *webClient) getUserInfo(ctx context.Context) (*webUserInfo, error) {
	// The user host is the one that returns both backup_drive_id and
	// resource_drive_id; the api host's /v2/user/get omits resource_drive_id.
	raw, err := c.getUserInfoRaw(ctx)
	if err != nil {
		return nil, err
	}
	var u webUserInfo
	if err := jsonUnmarshal(raw, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// getUserInfoRaw tries the user host first (richer drive fields), then the api
// host, then the legacy adrive path. A successful body without
// resource_drive_id is still accepted when the richer host is unavailable.
func (c *webClient) getUserInfoRaw(ctx context.Context) ([]byte, error) {
	if c.userBase != "" {
		if raw, _, err := c.do(ctx, c.userBase+"/v2/user/get", map[string]any{}); err == nil {
			var probe struct {
				ResourceDriveID string `json:"resource_drive_id"`
			}
			if jsonUnmarshal(raw, &probe) != nil || probe.ResourceDriveID != "" {
				return raw, nil
			}
		}
	}
	if raw, _, err := c.do(ctx, c.base()+"/v2/user/get", map[string]any{}); err == nil {
		return raw, nil
	}
	raw, _, err := c.do(ctx, c.base()+"/adrive/v1.0/user/getInfo", map[string]any{})
	return raw, err
}

type webFile struct {
	FileID        string `json:"file_id"`
	Name          string `json:"name"`
	Type          string `json:"type"` // file / folder
	Size          int64  `json:"size"`
	UpdatedAt     string `json:"updated_at"`
	CreatedAt     string `json:"created_at"`
	ParentFileID  string `json:"parent_file_id"`
	DriveID       string `json:"drive_id"`
	Category      string `json:"category"`
	FileExtension string `json:"file_extension"`
}

type webFileListResp struct {
	Items      []webFile `json:"items"`
	NextMarker string    `json:"next_marker"`
}

// listDir lists one directory, following markers up to a bounded page count.
func (c *webClient) listDir(ctx context.Context, driveID, parentID string, limit int) ([]webFile, string, error) {
	if parentID == "" {
		parentID = "root"
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var out []webFile
	marker := ""
	for page := 0; page < 50; page++ {
		payload := map[string]any{
			"drive_id":        driveID,
			"parent_file_id":  parentID,
			"limit":           limit,
			"marker":          marker,
			"order_by":        "updated_at",
			"order_direction": "DESC",
			"fields":          "*",
			"url_expire_sec":  1600,
		}
		raw, _, err := c.do(ctx, c.base()+"/adrive/v3/file/list", payload)
		if err != nil {
			return nil, "", err
		}
		var resp webFileListResp
		if err := jsonUnmarshal(raw, &resp); err != nil {
			return nil, "", err
		}
		out = append(out, resp.Items...)
		if resp.NextMarker == "" || len(resp.Items) == 0 {
			return out, "", nil
		}
		marker = resp.NextMarker
	}
	return out, marker, nil
}

// resolvePath walks /a/b to a file id, returning id + drive id.
func (c *webClient) resolvePath(ctx context.Context, driveID, path string) (fileID, parentID, resolvedDrive string, err error) {
	if driveID == "" {
		rec, rerr := c.token(ctx)
		if rerr != nil {
			return "", "", "", rerr
		}
		driveID = rec.workDrive()
	}
	resolvedDrive = driveID
	parts := splitRemotePath(path)
	parent := "root"
	for _, name := range parts {
		items, _, lerr := c.listDir(ctx, driveID, parent, 200)
		if lerr != nil {
			return "", "", "", lerr
		}
		next := ""
		for _, f := range items {
			if f.Type == "folder" && strings.EqualFold(f.Name, name) {
				next = f.FileID
				break
			}
		}
		if next == "" {
			return "", "", "", fmt.Errorf("remote directory not found: %s", path)
		}
		parent = next
	}
	return parent, parent, resolvedDrive, nil
}

type mkdirResp struct {
	FileID       string `json:"file_id"`
	ParentFileID string `json:"parent_file_id"`
	DriveID      string `json:"drive_id"`
	FileName     string `json:"file_name"`
	Type         string `json:"type"`
}

func (c *webClient) mkdir(ctx context.Context, driveID, parentID, name string) (*mkdirResp, error) {
	if driveID == "" {
		rec, err := c.token(ctx)
		if err != nil {
			return nil, err
		}
		driveID = rec.workDrive()
	}
	if parentID == "" {
		parentID = "root"
	}
	payload := map[string]any{
		"drive_id":        driveID,
		"parent_file_id":  parentID,
		"name":            name,
		"check_name_mode": "refuse",
		"type":            "folder",
	}
	raw, _, err := c.do(ctx, c.base()+"/adrive/v2/file/createWithFolders", payload)
	if err != nil {
		return nil, err
	}
	var r mkdirResp
	if err := jsonUnmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// createFolderPath creates every missing component of a remote path. It never
// deletes/moves/overwrites; an existing folder is reused.
func (c *webClient) mkdirPath(ctx context.Context, driveID, path string) (string, error) {
	parts := splitRemotePath(path)
	if len(parts) == 0 {
		return "root", nil
	}
	if driveID == "" {
		rec, err := c.token(ctx)
		if err != nil {
			return "", err
		}
		driveID = rec.workDrive()
	}
	parent := "root"
	for _, name := range parts {
		items, _, err := c.listDir(ctx, driveID, parent, 200)
		if err != nil {
			return "", err
		}
		found := ""
		for _, f := range items {
			if f.Type == "folder" && strings.EqualFold(f.Name, name) {
				found = f.FileID
				break
			}
		}
		if found != "" {
			parent = found
			continue
		}
		created, err := c.mkdir(ctx, driveID, parent, name)
		if err != nil {
			return "", err
		}
		parent = created.FileID
	}
	return parent, nil
}

// splitRemotePath splits "/a/b/" into ["a","b"], trimming empties.
func splitRemotePath(p string) []string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	raw := strings.Split(p, "/")
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
