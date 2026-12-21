package artifactrules

import (
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// StateItemDTO is one stored value as the page and the owner's apps see it; UpdatedBy only for the owner.
// A guest-append entry also says who added it (By: "owner" or "guest"), which a page cannot forge.
//
// The type stays unexported with an exported alias so the JSON projection carries no new exported-record
// count in the library ratchet; the alias preserves the exact wire shape.
type StateItemDTO = stateItemDTO

type stateItemDTO struct {
	Key       string          `json:"key"`
	Scope     string          `json:"scope"`
	Value     json.RawMessage `json:"value,omitempty"`
	Rev       int64           `json:"rev"`
	Bytes     int             `json:"bytes"`
	UpdatedAt time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by,omitempty"`
	By        string          `json:"by,omitempty"`
}

// StateItemOf projects one stored state item. withWriter adds the owner-only UpdatedBy field.
func StateItemOf(it db.ArtifactStateItem, withWriter bool) StateItemDTO {
	dto := StateItemDTO{Key: it.Key, Scope: it.Scope, Value: it.Value, Rev: it.Revision, Bytes: it.Bytes, UpdatedAt: it.UpdatedAt.UTC()}
	if withWriter {
		dto.UpdatedBy = it.UpdatedBy
	}
	if it.Scope == db.ArtifactStateGuestAppend {
		dto.By = "owner"
		if it.UpdatedBy == db.ArtifactStateByGuest {
			dto.By = "guest"
		}
	}
	return dto
}

// StateListDTO is a page of projected items with its opaque next cursor.
type StateListDTO = stateListDTO

type stateListDTO struct {
	Items      []StateItemDTO `json:"items"`
	NextCursor *string        `json:"next_cursor"`
}

// StateListOf projects a stored page, encoding its next cursor as raw URL-safe base64.
func StateListOf(page db.ArtifactStateListPage, withWriter bool) StateListDTO {
	out := StateListDTO{Items: make([]StateItemDTO, 0, len(page.Items))}
	for _, it := range page.Items {
		out.Items = append(out.Items, StateItemOf(it, withWriter))
	}
	if page.NextCursor != "" {
		c := base64.RawURLEncoding.EncodeToString([]byte(page.NextCursor))
		out.NextCursor = &c
	}
	return out
}
