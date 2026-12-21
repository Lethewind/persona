package nodekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

type inventoryCall func(context.Context, string, any, any) error

const (
	updateInventoryPageSize   = 100
	updateInventoryPageBudget = 1000
)

// Both a Node-owned stdio connection and a shared app-server use this same
// read-only RPC. A nil cache or omitted data is never an empty terminal list.
func UpdateBackground(ctx context.Context, call inventoryCall, thread string) (int, string, error) {
	items := []json.RawMessage{}
	processes, cursors := map[string]bool{}, map[string]bool{}
	cursor := ""
	for page := 0; page < updateInventoryPageBudget; page++ {
		var response struct {
			Data       *[]json.RawMessage `json:"data"`
			NextCursor *string            `json:"nextCursor"`
		}
		args := map[string]any{"threadId": thread, "limit": updateInventoryPageSize}
		if cursor != "" {
			args["cursor"] = cursor
		}
		if err := call(ctx, "thread/backgroundTerminals/list", args, &response); err != nil {
			return 0, "", fmt.Errorf("fresh background terminal inventory unavailable: %w", err)
		}
		if response.Data == nil {
			return 0, "", fmt.Errorf("explicit background terminal inventory unavailable")
		}
		for _, raw := range *response.Data {
			var item struct {
				ProcessID string `json:"processId"`
			}
			if err := json.Unmarshal(raw, &item); err != nil || item.ProcessID == "" || processes[item.ProcessID] {
				return 0, "", fmt.Errorf("invalid or duplicate background terminal identity")
			}
			processes[item.ProcessID] = true
			items = append(items, raw)
		}
		if response.NextCursor == nil || *response.NextCursor == "" {
			data, err := json.Marshal(items)
			if err != nil {
				return 0, "", err
			}
			digest := sha256.Sum256(data)
			return len(items), hex.EncodeToString(digest[:]), nil
		}
		cursor = *response.NextCursor
		if cursors[cursor] {
			return 0, "", fmt.Errorf("background terminal page cursor repeated")
		}
		cursors[cursor] = true
	}
	return 0, "", fmt.Errorf("background terminal page budget exceeded")
}

// The update contract requires an explicit list on every page, including an
// empty final page. Display APIs may remain tolerant of older servers.
func LoadedForUpdate(ctx context.Context, call inventoryCall) ([]string, error) {
	ids := []string{}
	cursor := ""
	seen := map[string]bool{}
	for pageNumber := 0; pageNumber < updateInventoryPageBudget; pageNumber++ {
		var page struct {
			Data       *[]string `json:"data"`
			NextCursor *string   `json:"nextCursor"`
		}
		args := map[string]any{"limit": updateInventoryPageSize}
		if cursor != "" {
			args["cursor"] = cursor
		}
		if err := call(ctx, "thread/loaded/list", args, &page); err != nil {
			return nil, err
		}
		if page.Data == nil {
			return nil, fmt.Errorf("explicit loaded thread list unavailable")
		}
		ids = append(ids, (*page.Data)...)
		if page.NextCursor == nil || *page.NextCursor == "" {
			return ids, nil
		}
		cursor = *page.NextCursor
		if seen[cursor] {
			return nil, fmt.Errorf("loaded thread page cursor repeated")
		}
		seen[cursor] = true
	}
	return nil, fmt.Errorf("loaded thread page budget exceeded")
}
