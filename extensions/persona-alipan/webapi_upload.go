package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Native recursive upload via the official web API.
//
// Flow (same as the Aliyun Drive web client / Apache-2.0 reference clients):
//  1. POST /v2/file/create_with_proof with part_info_list and optional pre_hash
//     (SHA-1 of the first 1 MiB) for instant-upload detection.
//  2. PUT each part bytes to the returned upload_url.
//  3. POST /v2/file/complete.
//
// The v2 endpoints accept the web Bearer token; no secp256k1 device signature
// is required for this path (verified against chyroc/go-aliyundrive). Device
// session signing can be added if the live account triggers risk control.

const nativePartSize = 1024 * 1024 * 8 // 8 MiB parts (well under the 1 GiB max)
const rapidHashPrefix = 1024 * 1024    // SHA-1 of first 1 MiB used as pre_hash

type uploadPartInfo struct {
	PartNumber int    `json:"part_number"`
	UploadURL  string `json:"upload_url,omitempty"`
}

type createProofReq struct {
	DriveID         string           `json:"drive_id"`
	PartInfoList    []uploadPartInfo `json:"part_info_list"`
	ParentFileID    string           `json:"parent_file_id"`
	Name            string           `json:"name"`
	Type            string           `json:"type"`
	CheckNameMode   string           `json:"check_name_mode"`
	Size            int64            `json:"size"`
	PreHash         string           `json:"pre_hash,omitempty"`
	ContentHash     string           `json:"content_hash,omitempty"`
	ContentHashName string           `json:"content_hash_name,omitempty"`
}

type createProofResp struct {
	FileID        string           `json:"file_id"`
	UploadID      string           `json:"upload_id"`
	PartInfoList  []uploadPartInfo `json:"part_info_list"`
	RapidUpload   bool             `json:"rapid_upload"`
	RapidUploadOK bool             `json:"rapid_upload_ok"`
}

type completeReq struct {
	DriveID  string `json:"drive_id"`
	UploadID string `json:"upload_id"`
	FileID   string `json:"file_id"`
}

type uploadResult struct {
	FileID        string `json:"file_id"`
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	Rapid         bool   `json:"rapid_upload"`
	UploadedParts int    `json:"uploaded_parts"`
}

// uploadFile uploads one local file into parentID.
func (c *webClient) uploadFile(ctx context.Context, driveID, parentID, localPath, name string) (*uploadResult, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	if driveID == "" {
		rec, err := c.token(ctx)
		if err != nil {
			return nil, err
		}
		driveID = rec.workDrive()
	}
	// SHA-1 of first 1 MiB for rapid-upload pre-check.
	preHash, _ := hashPrefixSHA1(f, rapidHashPrefix)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	partCount := int((size + nativePartSize - 1) / nativePartSize)
	if partCount == 0 {
		partCount = 1
	}
	parts := make([]uploadPartInfo, 0, partCount)
	for i := 1; i <= partCount; i++ {
		parts = append(parts, uploadPartInfo{PartNumber: i})
	}
	req := createProofReq{
		DriveID:         driveID,
		PartInfoList:    parts,
		ParentFileID:    parentID,
		Name:            name,
		Type:            "file",
		CheckNameMode:   "auto_rename",
		Size:            size,
		PreHash:         preHash,
		ContentHashName: "sha1",
	}
	raw, _, err := c.do(ctx, c.base()+"/v2/file/create_with_proof", req)
	if err != nil {
		return nil, fmt.Errorf("create upload proof: %w", err)
	}
	var proof createProofResp
	if err := jsonUnmarshal(raw, &proof); err != nil {
		return nil, err
	}

	// Rapid upload: server already has the content.
	if proof.RapidUpload || proof.RapidUploadOK || len(proof.PartInfoList) == 0 && proof.FileID != "" && size == 0 {
		return &uploadResult{FileID: proof.FileID, Name: name, Size: size, Rapid: true}, nil
	}

	// Map part numbers to signed upload URLs returned by the server.
	urlByPart := map[int]string{}
	for _, p := range proof.PartInfoList {
		urlByPart[p.PartNumber] = p.UploadURL
	}
	uploaded := 0
	buf := make([]byte, nativePartSize)
	for partNo := 1; partNo <= partCount; partNo++ {
		n, rerr := io.ReadFull(f, buf)
		if rerr != nil && rerr != io.ErrUnexpectedEOF && rerr != io.EOF {
			return nil, rerr
		}
		if n == 0 {
			break
		}
		u := urlByPart[partNo]
		if u == "" {
			return nil, fmt.Errorf("server did not return upload url for part %d", partNo)
		}
		if err := c.putPart(ctx, u, buf[:n]); err != nil {
			return nil, fmt.Errorf("upload part %d: %w", partNo, err)
		}
		uploaded++
	}

	if proof.UploadID != "" {
		if _, _, err := c.do(ctx, c.base()+"/v2/file/complete", completeReq{
			DriveID: driveID, UploadID: proof.UploadID, FileID: proof.FileID,
		}); err != nil {
			return nil, fmt.Errorf("complete upload: %w", err)
		}
	}
	return &uploadResult{FileID: proof.FileID, Name: name, Size: size, UploadedParts: uploaded}, nil
}

// putPart uploads raw bytes to a signed OSS URL (no auth headers; URL is
// signed). It MUST NOT set Content-Type: the create_with_proof upload URL is
// pre-signed with an empty Content-Type in the OSS StringToSign. Sending any
// Content-Type (e.g. application/octet-stream) changes the second line of the
// canonical string and OSS rejects the PUT with 403 SignatureDoesNotMatch
// (verified against a live account). With a *bytes.Reader and no header set,
// Go sends no Content-Type at all, which matches the signature.
func (c *webClient) putPart(ctx context.Context, uploadURL string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return fmt.Errorf("part PUT status %d: %s", resp.StatusCode, clip(string(b), 300))
	}
	return nil
}

// hashPrefixSHA1 returns the hex SHA-1 of up to n bytes from the current offset.
func hashPrefixSHA1(r io.Reader, n int64) (string, error) {
	h := sha1.New()
	lr := io.LimitReader(r, n)
	if _, err := io.Copy(h, lr); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// nativeUpload is the tool entry: create remote folders, recursively upload.
func (a *app) nativeUpload(ctx context.Context, args toolArgs) (any, error) {
	local := strings.TrimSpace(args.LocalPath)
	remote := strings.TrimSpace(args.RemoteDir)
	if local == "" || remote == "" {
		return map[string]any{"ok": false, "error": "bad_args", "message": "local_path and remote_dir are required"}, nil
	}
	if err := validateRemotePath(remote); err != nil {
		return map[string]any{"ok": false, "error": "bad_path", "message": err.Error()}, nil
	}
	info, err := os.Stat(local)
	if err != nil {
		return map[string]any{"ok": false, "error": "local_not_found", "message": err.Error()}, nil
	}
	if a.web == nil {
		return map[string]any{"ok": false, "error": "not_initialized", "message": "web client unavailable"}, nil
	}
	driveID, _, err := a.web.resolveWorkDrive(ctx)
	if err != nil {
		return map[string]any{"ok": false, "error": "not_logged_in", "message": err.Error()}, nil
	}

	// Resolve/create the target remote directory (idempotent).
	targetID, err := a.web.mkdirPath(ctx, driveID, remote)
	if err != nil {
		return map[string]any{"ok": false, "error": "mkdir_failed", "message": clip(err.Error(), 600)}, nil
	}

	localFiles, localBytes, _ := countLocalTree(local)
	if !info.IsDir() {
		// Single file: place directly in remote dir.
		res, uerr := a.web.uploadFile(ctx, driveID, targetID, local, filepath.Base(local))
		if uerr != nil {
			return map[string]any{"ok": false, "error": "upload_failed", "message": clip(uerr.Error(), 600)}, nil
		}
		return map[string]any{
			"ok": true, "local_path": local, "remote_dir": remote,
			"local_file_count": 1, "local_total_bytes": info.Size(),
			"uploaded": []any{res}, "rapid_upload": res.Rapid, "source": "official_web_api",
		}, nil
	}

	// Directory: walk and recreate subdirectories, upload files preserving
	// relative structure.
	uploaded := 0
	var bytesUploaded int64
	var failed []string
	rapid := 0
	walkErr := filepath.WalkDir(local, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			failed = append(failed, path+": "+werr.Error())
			return nil
		}
		rel, rerr := filepath.Rel(local, path)
		if rerr != nil {
			failed = append(failed, path+": "+rerr.Error())
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." {
				remoteSub := strings.TrimSuffix(remote, "/") + "/" + rel
				if _, merr := a.web.mkdirPath(ctx, driveID, remoteSub); merr != nil {
					failed = append(failed, rel+": "+merr.Error())
				}
			}
			return nil
		}
		dirRel := filepath.Dir(rel)
		parentRemote := remote
		if dirRel != "." {
			parentRemote = strings.TrimSuffix(remote, "/") + "/" + filepath.ToSlash(dirRel)
		}
		parentID, perr := a.web.mkdirPath(ctx, driveID, parentRemote)
		if perr != nil {
			failed = append(failed, rel+": "+perr.Error())
			return nil
		}
		res, uerr := a.web.uploadFile(ctx, driveID, parentID, path, d.Name())
		if uerr != nil {
			failed = append(failed, rel+": "+uerr.Error())
			return nil
		}
		uploaded++
		bytesUploaded += res.Size
		if res.Rapid {
			rapid++
		}
		return nil
	})
	if walkErr != nil {
		failed = append(failed, walkErr.Error())
	}
	return map[string]any{
		"ok":                 len(failed) == 0,
		"local_path":         local,
		"remote_dir":         remote,
		"local_file_count":   localFiles,
		"local_total_bytes":  localBytes,
		"uploaded_count":     uploaded,
		"uploaded_bytes":     bytesUploaded,
		"rapid_upload_count": rapid,
		"failed":             failed,
		"source":             "official_web_api",
	}, nil
}
