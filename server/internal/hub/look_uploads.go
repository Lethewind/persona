package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/hub/lookupload"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lookmedia"
)

// Uploaded looks (docs/apple/persona.md "Uploading an image", #2404, #15449): the user makes Persona's avatar from one
// or more still or animated pictures of their own in the apps, optionally with per-state pictures and a theme color,
// and edits or deletes it later. The hub turns the pictures into a format-1 persona package in personas/u-<hex>/, so
// every app that shows packages shows it. Only packages made this way can be edited or deleted here: one placed by
// hand, a built-in one and an extension's are left alone.
//
// The avatar sizes (64–512) are always still (frame 0). Automatic states follow the main picture (animating with it
// when animated, with each state's mark drawn on every frame; automatic offline stays still, frame 0, gray, asleep).
// States with their own picture get the state's mark on every frame unless mark is false (idle has no mark). Unmarked
// generated frames are kept in .edit/ (ignored by persona.go) so PATCH can toggle marks or revert states to automatic
// without storing original uploaded bytes.

const (
	lookUploadIDPrefix       = "u-"
	lookUploadMaxBody        = 34 << 20                   // JSON body: 24 MB of images in base64 (32 MB) plus JSON overhead
	lookUploadMaxImage       = lookmedia.MaxImageBytes    // 8 MB per picture
	lookUploadMaxTotalImages = lookmedia.MaxRequestImages // 24 MB across all pictures in one request
	lookUploadMaxPixels      = lookmedia.MaxCanvasPixels  // 40M pixels per frame canvas
	lookUploadMinSide        = lookmedia.MinSide          // 64 px minimum side
	lookUploadMaxLooks       = 50
	lookUploadMaxName        = 40
	lookUploadMaxSub         = 80
)

// lookUploadsMu keeps concurrent uploads, edits and deletes from counting or writing the directory at once.
var lookUploadsMu sync.Mutex

// lookSwapMu coordinates directory swaps and removals against concurrent package walks (os.DirFS opens directory
// handles across multiple syscalls, so removing a swapped-out old directory while a walk holds an open dirfd to it
// would otherwise produce an empty directory read). Only the short rename/swap+remove step takes the write lock.
var lookSwapMu sync.RWMutex

// lookUploadCrop is the JSON crop rectangle on POST and PATCH /api/v1/looks/uploads.
type lookUploadCrop struct {
	X    int `json:"x"`
	Y    int `json:"y"`
	Side int `json:"side"`
}

func (c *lookUploadCrop) toMedia() *lookmedia.Crop {
	if c == nil {
		return nil
	}
	v := lookmedia.NewCrop(c.X, c.Y, c.Side)
	return &v
}

// lookUploadStateInput is one state entry in POST or PATCH /api/v1/looks/uploads.
type lookUploadStateInput struct {
	Image *string         `json:"image,omitempty"`
	Crop  *lookUploadCrop `json:"crop,omitempty"`
	Mark  *bool           `json:"mark,omitempty"`
	Auto  *bool           `json:"auto,omitempty"`
}

// lookUploadRequest is POST /api/v1/looks/uploads's body.
type lookUploadRequest struct {
	Name     string                          `json:"name"`
	Subtitle string                          `json:"subtitle"`
	Image    string                          `json:"image"`
	Crop     *lookUploadCrop                 `json:"crop,omitempty"`
	States   map[string]lookUploadStateInput `json:"states,omitempty"`
	Color    string                          `json:"color,omitempty"`
	Choose   bool                            `json:"choose"`
}

// lookPatchResponse is PATCH /api/v1/looks/uploads/{id}'s response body.
type lookPatchResponse struct {
	Look lookView `json:"look"`
}

// personasChangedEvent notifies connected clients that the personas / looks list changed.
type personasChangedEvent struct {
	Type string `json:"type"`
}

// lookPatchRequest is PATCH /api/v1/looks/uploads/{id}'s body.
type lookPatchRequest struct {
	Name     *string                         `json:"name,omitempty"`
	Subtitle *string                         `json:"subtitle,omitempty"`
	Image    *string                         `json:"image,omitempty"`
	Crop     *lookUploadCrop                 `json:"crop,omitempty"`
	States   map[string]lookUploadStateInput `json:"states,omitempty"`
	Color    *string                         `json:"color,omitempty"`
}

// lookUploadError is a refusal to tell the user: its status and stable code, with the message in their language.
type lookUploadError struct {
	status int
	code   string
	err    error
}

func (e *lookUploadError) Error() string { return e.err.Error() }

func lookUploadRefusal(status int, code string, args ...i18n.Args) *lookUploadError {
	return &lookUploadError{status: status, code: code, err: i18n.Err("hub-look_uploads."+code, args...)}
}

func (h *Hub) lookUploadRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /api/v1/looks/uploads", func(w http.ResponseWriter, r *http.Request) {
		var body lookUploadRequest
		if err := decodeJSONBody(w, r, &body, lookUploadMaxBody); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeLookUploadErr(w, lookUploadRefusal(http.StatusRequestEntityTooLarge, "too_large", i18n.Args{"mb": lookUploadMaxTotalImages >> 20}))
				return
			}
			writeBodyErr(w, err, err)
			return
		}
		view, cur, err := h.uploadLook(r.Context(), body)
		if err != nil {
			writeLookUploadErr(w, err)
			return
		}
		out := map[string]any{"look": view}
		if cur != nil {
			out["current"] = cur
		}
		writeJSON(w, out)
	})
	api.HandleFunc("PATCH /api/v1/looks/uploads/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body lookPatchRequest
		if err := decodeJSONBody(w, r, &body, lookUploadMaxBody); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeLookUploadErr(w, lookUploadRefusal(http.StatusRequestEntityTooLarge, "too_large", i18n.Args{"mb": lookUploadMaxTotalImages >> 20}))
				return
			}
			writeBodyErr(w, err, err)
			return
		}
		view, err := h.patchUploadedLook(r.Context(), r.PathValue("id"), body)
		if err != nil {
			writeLookUploadErr(w, err)
			return
		}
		writeJSON(w, lookPatchResponse{Look: view})
	})
	api.HandleFunc("DELETE /api/v1/looks/uploads/{id}", func(w http.ResponseWriter, r *http.Request) {
		cur, err := h.deleteUploadedLook(r.Context(), r.PathValue("id"))
		if err != nil {
			writeLookUploadErr(w, err)
			return
		}
		writeJSON(w, map[string]any{"current": cur})
	})
}

func writeLookUploadErr(w http.ResponseWriter, err error) {
	var refusal *lookUploadError
	if errors.As(err, &refusal) {
		writeErrCode(w, refusal.status, refusal.code, refusal.err)
		return
	}
	writeErr(w, http.StatusInternalServerError, err)
}

// uploadLook makes a package from the uploaded picture(s), and chooses it when asked. It returns the new look as
// GET /api/v1/looks lists it, and the choice when it chose it.
func (h *Hub) uploadLook(ctx context.Context, req lookUploadRequest) (lookView, *lookCurrent, error) {
	name, subtitle, err := lookUploadNames(req.Name, req.Subtitle)
	if err != nil {
		return lookView{}, nil, err
	}
	colorMode, chosenColor, err := parseLookColorChoice(req.Color, true)
	if err != nil {
		return lookView{}, nil, err
	}

	// Validate state keys and field shapes + check total image byte budget before decoding any image.
	var totalBytes int64
	mainRaw, err := decodeLookBase64(req.Image, true)
	if err != nil {
		return lookView{}, nil, err
	}
	totalBytes += int64(len(mainRaw))

	type parsedStateReq struct {
		raw  []byte
		crop *lookUploadCrop
		mark bool
	}
	stateReqs := make(map[string]parsedStateReq, len(req.States))
	for st, in := range req.States {
		if !isPersonaState(st) {
			return lookView{}, nil, lookUploadRefusal(http.StatusBadRequest, "bad_state")
		}
		if in.Auto != nil && *in.Auto {
			return lookView{}, nil, lookUploadRefusal(http.StatusBadRequest, "bad_fields")
		}
		if in.Image == nil {
			if in.Mark != nil {
				return lookView{}, nil, lookUploadRefusal(http.StatusBadRequest, "mark_without_image")
			}
			return lookView{}, nil, lookUploadRefusal(http.StatusBadRequest, "bad_fields")
		}
		raw, err := decodeLookBase64(*in.Image, false)
		if err != nil {
			return lookView{}, nil, err
		}
		totalBytes += int64(len(raw))
		if totalBytes > lookUploadMaxTotalImages {
			return lookView{}, nil, lookUploadRefusal(http.StatusRequestEntityTooLarge, "too_large", i18n.Args{"mb": lookUploadMaxTotalImages >> 20})
		}
		mark := true
		if st == "idle" {
			mark = false
		} else if in.Mark != nil {
			mark = *in.Mark
		}
		stateReqs[st] = parsedStateReq{raw: raw, crop: in.Crop, mark: mark}
	}

	mainFrames, err := decodeAndNormalizeLook(mainRaw, req.Crop.toMedia())
	if err != nil {
		return lookView{}, nil, err
	}

	ownStates := make(map[string]lookupload.OwnState, len(stateReqs))
	for st, sr := range stateReqs {
		frames, err := decodeAndNormalizeLook(sr.raw, sr.crop.toMedia())
		if err != nil {
			return lookView{}, nil, err
		}
		ownStates[st] = lookupload.NewOwnState(frames, sr.mark)
	}

	lookUploadsMu.Lock()
	defer lookUploadsMu.Unlock()
	if n := h.uploadedLookCount(); n >= lookUploadMaxLooks {
		return lookView{}, nil, lookUploadRefusal(http.StatusConflict, "too_many", i18n.Args{"max": lookUploadMaxLooks})
	}
	id, err := h.newUploadID()
	if err != nil {
		return lookView{}, nil, err
	}
	files, err := lookupload.BuildFiles(personaStates, personaFormat, extension.DefaultLook, id, name, subtitle, mainFrames, ownStates, colorMode, chosenColor, time.Now().UTC().Truncate(time.Second))
	if err != nil {
		return lookView{}, nil, err
	}
	if err := h.writeUploadedLook(id, files); err != nil {
		return lookView{}, nil, err
	}
	h.logf("look %s uploaded (%s)", id, name)
	h.broadcast(map[string]any{"type": "personas"})
	h.meshTouch()

	looks := h.looks()
	var view lookView
	for _, v := range looks {
		if v.ID == id {
			view = v
		}
	}
	if view.ID == "" { // written but not listed: it would never show, so it is not kept either
		_ = os.RemoveAll(filepath.Join(h.personasDir(), id))
		return lookView{}, nil, fmt.Errorf("look %s was written but does not check out", id)
	}
	if !req.Choose || h.store == nil {
		return view, nil, nil
	}
	cur, err := h.chooseLook(ctx, id, looks)
	if err != nil {
		return view, nil, err
	}
	return view, &cur, nil
}

// patchUploadedLook edits an existing uploaded look in place (keeping its id, changing rev, swapping atomically).
func (h *Hub) patchUploadedLook(ctx context.Context, id string, req lookPatchRequest) (lookView, error) {
	if !personaIDPattern.MatchString(id) {
		return lookView{}, lookUploadRefusal(http.StatusNotFound, "not_found")
	}
	if req.Crop != nil && req.Image == nil {
		return lookView{}, lookUploadRefusal(http.StatusBadRequest, "bad_fields")
	}
	if req.Name == nil && req.Subtitle == nil && req.Image == nil && req.Color == nil && len(req.States) == 0 {
		return lookView{}, lookUploadRefusal(http.StatusBadRequest, "bad_fields")
	}

	// Validate inputs that do not depend on disk state and enforce byte budgets before decoding.
	var (
		newName     *string
		newSubtitle *string
		newColor    string // "" unchanged, "auto", or "#RRGGBB"
		chosenColor color.NRGBA
		totalBytes  int64
		newMainRaw  []byte
	)
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return lookView{}, lookUploadRefusal(http.StatusBadRequest, "no_name")
		}
		if !lookUploadText(n) || utf8.RuneCountInString(n) > lookUploadMaxName {
			return lookView{}, lookUploadRefusal(http.StatusBadRequest, "bad_name", i18n.Args{"max": lookUploadMaxName})
		}
		newName = &n
	}
	if req.Subtitle != nil {
		s := strings.TrimSpace(*req.Subtitle)
		if !lookUploadText(s) || utf8.RuneCountInString(s) > lookUploadMaxSub {
			return lookView{}, lookUploadRefusal(http.StatusBadRequest, "bad_subtitle", i18n.Args{"max": lookUploadMaxSub})
		}
		newSubtitle = &s
	}
	if req.Color != nil {
		mode, col, err := parseLookColorChoice(*req.Color, false)
		if err != nil {
			return lookView{}, err
		}
		newColor, chosenColor = mode, col
	}
	if req.Image != nil {
		raw, err := decodeLookBase64(*req.Image, true)
		if err != nil {
			return lookView{}, err
		}
		newMainRaw = raw
		totalBytes += int64(len(raw))
	}

	type patchStateReq struct {
		auto     bool
		raw      []byte
		crop     *lookUploadCrop
		hasImage bool
		hasMark  bool
		mark     bool
	}
	stateUpdates := make(map[string]patchStateReq, len(req.States))
	for st, in := range req.States {
		if !isPersonaState(st) {
			return lookView{}, lookUploadRefusal(http.StatusBadRequest, "bad_state")
		}
		if in.Auto != nil && *in.Auto {
			if in.Image != nil || in.Crop != nil || in.Mark != nil {
				return lookView{}, lookUploadRefusal(http.StatusBadRequest, "bad_fields")
			}
			stateUpdates[st] = patchStateReq{auto: true}
			continue
		}
		if in.Image != nil {
			raw, err := decodeLookBase64(*in.Image, false)
			if err != nil {
				return lookView{}, err
			}
			totalBytes += int64(len(raw))
			if totalBytes > lookUploadMaxTotalImages {
				return lookView{}, lookUploadRefusal(http.StatusRequestEntityTooLarge, "too_large", i18n.Args{"mb": lookUploadMaxTotalImages >> 20})
			}
			mark := true
			if st == "idle" {
				mark = false
			} else if in.Mark != nil {
				mark = *in.Mark
			}
			stateUpdates[st] = patchStateReq{raw: raw, crop: in.Crop, hasImage: true, hasMark: true, mark: mark}
			continue
		}
		if in.Crop != nil {
			return lookView{}, lookUploadRefusal(http.StatusBadRequest, "bad_fields")
		}
		if in.Mark != nil {
			mark := *in.Mark
			if st == "idle" {
				mark = false
			}
			stateUpdates[st] = patchStateReq{hasMark: true, mark: mark}
			continue
		}
		return lookView{}, lookUploadRefusal(http.StatusBadRequest, "bad_fields")
	}

	// Decode uploaded images before taking the directory lock so CPU work doesn't block unrelated operations,
	// wait: check existence/ownership after locking so invalid ids still fail fast on bad inputs OR check lock first?
	// Check look existence first for 404/409 semantics even if a client sends a mark-only update!
	lookUploadsMu.Lock()
	defer lookUploadsMu.Unlock()

	dir := filepath.Join(h.personasDir(), id)
	rawManifest, err := os.ReadFile(filepath.Join(dir, "persona.json"))
	if errors.Is(err, os.ErrNotExist) {
		// Check if it is a built-in or extension look (exists in looks list, but not an uploaded dir).
		if h.hasNonUploadedLook(id) {
			return lookView{}, lookUploadRefusal(http.StatusConflict, "not_uploaded")
		}
		return lookView{}, lookUploadRefusal(http.StatusNotFound, "not_found")
	} else if err != nil {
		return lookView{}, err
	}
	var existing lookupload.Manifest
	if err := json.Unmarshal(rawManifest, &existing); err != nil || existing.Source().Kind() != lookupload.Kind {
		return lookView{}, lookUploadRefusal(http.StatusConflict, "not_uploaded")
	}

	// Validate mark-only toggles against existing own states before heavy image decoding.
	for st, upd := range stateUpdates {
		if !upd.auto && !upd.hasImage && upd.hasMark {
			if cur, ok := existing.Source().States()[st]; !ok || !cur.Own() {
				return lookView{}, lookUploadRefusal(http.StatusBadRequest, "mark_without_image")
			}
		}
	}

	// Decode new main / state images now.
	var newMainFrames []lookmedia.Frame
	if len(newMainRaw) > 0 {
		newMainFrames, err = decodeAndNormalizeLook(newMainRaw, req.Crop.toMedia())
		if err != nil {
			return lookView{}, err
		}
	}
	decodedStateFrames := make(map[string][]lookmedia.Frame)
	for st, upd := range stateUpdates {
		if upd.hasImage {
			frames, err := decodeAndNormalizeLook(upd.raw, upd.crop.toMedia())
			if err != nil {
				return lookView{}, err
			}
			decodedStateFrames[st] = frames
		}
	}

	// Prepare the complete next package file set.
	files := map[string][]byte{}
	avatarSizes := map[string]string{}
	if len(newMainFrames) > 0 {
		if err := lookupload.AddAvatarFiles(files, avatarSizes, newMainFrames[0].Image()); err != nil {
			return lookView{}, err
		}
		if len(newMainFrames) > 1 {
			b, err := lookupload.EncodeEditFrames(newMainFrames)
			if err != nil {
				return lookView{}, err
			}
			files[lookupload.EditDir+"/main.png"] = b
		}
	} else {
		for sz, rel := range existing.AvatarSizes() {
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
			if err != nil {
				return lookView{}, err
			}
			files[rel] = b
			avatarSizes[sz] = rel
		}
		if b, err := os.ReadFile(filepath.Join(dir, lookupload.EditDir, "main.png")); err == nil {
			files[lookupload.EditDir+"/main.png"] = b
		}
	}

	var cachedMainFrames []lookmedia.Frame
	if len(newMainFrames) > 0 {
		cachedMainFrames = newMainFrames
	}
	loadMainFrames := func() ([]lookmedia.Frame, error) {
		if len(cachedMainFrames) > 0 {
			return cachedMainFrames, nil
		}
		if b, ok := files[lookupload.EditDir+"/main.png"]; ok {
			anim, err := lookmedia.Decode(b)
			if err != nil {
				return nil, err
			}
			cachedMainFrames = anim.Frames()
			return cachedMainFrames, nil
		}
		// Legacy or still upload: read the largest avatar PNG.
		bestSide := 0
		bestRel := ""
		for sz, rel := range avatarSizes {
			if n, _ := strconv.Atoi(sz); n > bestSide {
				bestSide, bestRel = n, rel
			}
		}
		if bestRel == "" {
			return nil, errors.New("existing uploaded look has no avatar file")
		}
		anim, err := lookmedia.Decode(files[bestRel])
		if err != nil {
			return nil, err
		}
		cachedMainFrames = anim.Frames()
		return cachedMainFrames, nil
	}

	nextSourceStates := make(map[string]lookupload.SourceState)
	for st, v := range existing.Source().States() {
		if v.Own() {
			nextSourceStates[st] = v
		}
	}
	nextDotStates := make(map[string]lookupload.DotState, len(personaStates))

	for _, st := range personaStates {
		dotFile := "dot/" + st + ".png"
		editFile := lookupload.EditDir + "/" + st + ".png"
		upd, hasUpd := stateUpdates[st]

		switch {
		case hasUpd && upd.auto:
			delete(nextSourceStates, st)
			mf, err := loadMainFrames()
			if err != nil {
				return lookView{}, err
			}
			entry, data, err := lookupload.RenderAutoDotState(st, mf)
			if err != nil {
				return lookView{}, err
			}
			files[dotFile] = data
			nextDotStates[st] = entry

		case hasUpd && upd.hasImage:
			stFrames := decodedStateFrames[st]
			editBytes, err := lookupload.EncodeEditFrames(stFrames)
			if err != nil {
				return lookView{}, err
			}
			files[editFile] = editBytes
			entry, data, err := lookupload.RenderOwnDotState(st, stFrames, upd.mark)
			if err != nil {
				return lookView{}, err
			}
			files[dotFile] = data
			nextDotStates[st] = entry
			nextSourceStates[st] = lookupload.NewSourceState(true, upd.mark)

		case hasUpd && upd.hasMark:
			editBytes, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(editFile)))
			if err != nil {
				return lookView{}, fmt.Errorf("load %s: %w", editFile, err)
			}
			anim, err := lookmedia.Decode(editBytes)
			if err != nil {
				return lookView{}, err
			}
			files[editFile] = editBytes
			entry, data, err := lookupload.RenderOwnDotState(st, anim.Frames(), upd.mark)
			if err != nil {
				return lookView{}, err
			}
			files[dotFile] = data
			nextDotStates[st] = entry
			nextSourceStates[st] = lookupload.NewSourceState(true, upd.mark)

		default:
			if cur, own := nextSourceStates[st]; own && cur.Own() {
				// Untouched own state: copy existing dot and .edit files.
				dotBytes, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(dotFile)))
				if err != nil {
					return lookView{}, err
				}
				files[dotFile] = dotBytes
				if eb, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(editFile))); err == nil {
					files[editFile] = eb
				}
				if oldSpec, ok := existing.DotStates()[st]; ok && oldSpec.File() != "" {
					nextDotStates[st] = oldSpec
				} else {
					nextDotStates[st] = lookupload.NewDotState(dotFile)
				}
			} else if len(newMainFrames) > 0 {
				// Automatic state regenerated from new main picture.
				entry, data, err := lookupload.RenderAutoDotState(st, newMainFrames)
				if err != nil {
					return lookView{}, err
				}
				files[dotFile] = data
				nextDotStates[st] = entry
			} else {
				// Untouched automatic state: preserve existing dot bytes and manifest spec.
				dotBytes, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(dotFile)))
				if err != nil {
					return lookView{}, err
				}
				files[dotFile] = dotBytes
				if oldSpec, ok := existing.DotStates()[st]; ok && oldSpec.File() != "" {
					nextDotStates[st] = oldSpec
				} else {
					nextDotStates[st] = lookupload.NewDotState(dotFile)
				}
			}
		}
	}

	nextName := existing.Name()
	if newName != nil {
		nextName = *newName
	}
	nextSubtitle := existing.Subtitle()
	if newSubtitle != nil {
		nextSubtitle = *newSubtitle
	}

	nextColors := existing.Colors()
	nextSourceColor := existing.Source().Color()
	switch {
	case newColor == "auto":
		mf, err := loadMainFrames()
		if err != nil {
			return lookView{}, err
		}
		p, s := lookmedia.ExtractAutoSeed(mf[0].Image())
		pal := lookmedia.Palette(p, s)
		nextColors = &pal
		nextSourceColor = lookupload.NewSourceColor(lookmedia.FormatHexColor(p), true)
	case newColor != "":
		pal := lookmedia.Palette(chosenColor, lookmedia.DefaultSecondary(chosenColor))
		nextColors = &pal
		nextSourceColor = lookupload.NewSourceColor(newColor, false)
	case len(newMainFrames) > 0 && (existing.Source().Color() == nil || existing.Source().Color().Auto()):
		p, s := lookmedia.ExtractAutoSeed(newMainFrames[0].Image())
		pal := lookmedia.Palette(p, s)
		nextColors = &pal
		nextSourceColor = lookupload.NewSourceColor(lookmedia.FormatHexColor(p), true)
	}

	uploadedAt := existing.Source().UploadedAt()
	if uploadedAt == "" {
		uploadedAt = time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	manifestBytes, err := lookupload.MarshalManifest(personaFormat, extension.DefaultLook, id, nextName, nextSubtitle, avatarSizes, nextDotStates, nextColors, lookupload.NewSource(
		lookupload.Kind,
		uploadedAt,
		nextSourceColor,
		nextSourceStates,
	))
	if err != nil {
		return lookView{}, err
	}
	files["persona.json"] = manifestBytes

	if err := h.replaceUploadedLook(id, files); err != nil {
		return lookView{}, err
	}
	h.logf("look %s updated (%s)", id, nextName)
	h.broadcast(personasChangedEvent{Type: "personas"})
	h.meshTouch()

	looks := h.looks()
	for _, v := range looks {
		if v.ID == id {
			return v, nil
		}
	}
	return lookView{}, fmt.Errorf("look %s was updated but does not check out", id)
}

func (h *Hub) hasNonUploadedLook(id string) bool {
	for _, p := range h.personaPackages() {
		if p.id == id {
			return !isUploadedManifest(p.raw)
		}
	}
	return false
}

// deleteUploadedLook deletes a package the hub made from an upload. When it was the chosen look, the default is chosen.
func (h *Hub) deleteUploadedLook(ctx context.Context, id string) (lookCurrent, error) {
	if !personaIDPattern.MatchString(id) {
		return lookCurrent{}, lookUploadRefusal(http.StatusNotFound, "not_found")
	}
	lookUploadsMu.Lock()
	defer lookUploadsMu.Unlock()
	dir := filepath.Join(h.personasDir(), id)
	raw, err := os.ReadFile(filepath.Join(dir, "persona.json"))
	if errors.Is(err, os.ErrNotExist) {
		return lookCurrent{}, lookUploadRefusal(http.StatusNotFound, "not_found")
	} else if err != nil {
		return lookCurrent{}, err
	}
	if !isUploadedManifest(raw) {
		return lookCurrent{}, lookUploadRefusal(http.StatusConflict, "not_uploaded")
	}
	// Out of the list in one step (the hub skips dot directories), then off the disk.
	gone := filepath.Join(h.personasDir(), "."+id+".gone-"+randomHex(4))
	lookSwapMu.Lock()
	err = os.Rename(dir, gone)
	var removeErr error
	if err == nil {
		removeErr = os.RemoveAll(gone)
	}
	lookSwapMu.Unlock()
	if err != nil {
		return lookCurrent{}, err
	}
	if removeErr != nil {
		h.logf("look %s: remove %s: %v", id, gone, removeErr)
	}
	h.logf("look %s deleted", id)
	h.broadcast(map[string]any{"type": "personas"})
	h.meshTouch()

	looks := h.looks()
	chosen, err := h.lookChoice(ctx)
	if err != nil {
		return lookCurrent{}, err
	}
	if chosen != nil && chosen.ID == id {
		return h.chooseLook(ctx, extension.DefaultLook, looks)
	}
	return lookCurrentOf(chosen, looks), nil
}

// lookUploadNames are the name and subtitle as the package keeps them: trimmed, the name required, both bounded and
// free of control and bidi formatting characters.
func lookUploadNames(name, subtitle string) (string, string, error) {
	name, subtitle = strings.TrimSpace(name), strings.TrimSpace(subtitle)
	if name == "" {
		return "", "", lookUploadRefusal(http.StatusBadRequest, "no_name")
	}
	if !lookUploadText(name) || utf8.RuneCountInString(name) > lookUploadMaxName {
		return "", "", lookUploadRefusal(http.StatusBadRequest, "bad_name", i18n.Args{"max": lookUploadMaxName})
	}
	if !lookUploadText(subtitle) || utf8.RuneCountInString(subtitle) > lookUploadMaxSub {
		return "", "", lookUploadRefusal(http.StatusBadRequest, "bad_subtitle", i18n.Args{"max": lookUploadMaxSub})
	}
	return name, subtitle, nil
}

func lookUploadText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return false
		}
	}
	return true
}

func parseLookColorChoice(raw string, allowEmptyAuto bool) (mode string, parsed color.NRGBA, err error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		if allowEmptyAuto {
			return "auto", color.NRGBA{}, nil
		}
		return "", color.NRGBA{}, lookUploadRefusal(http.StatusBadRequest, "bad_color")
	}
	if v == "auto" {
		return "auto", color.NRGBA{}, nil
	}
	c, hex, err := lookmedia.ParseHexColor(v)
	if err != nil {
		return "", color.NRGBA{}, lookUploadRefusal(http.StatusBadRequest, "bad_color")
	}
	return hex, c, nil
}

// decodeLookBase64 decodes one base64 (or data: URL) image payload, bounded by lookUploadMaxImage before decoding.
func decodeLookBase64(b64 string, emptyIsNoImage bool) ([]byte, error) {
	b64 = strings.TrimSpace(b64)
	if i := strings.Index(b64, ";base64,"); strings.HasPrefix(b64, "data:") && i >= 0 { // a data: URL is fine too
		b64 = b64[i+len(";base64,"):]
	}
	if b64 == "" {
		if emptyIsNoImage {
			return nil, lookUploadRefusal(http.StatusBadRequest, "no_image")
		}
		return nil, lookUploadRefusal(http.StatusBadRequest, "not_image")
	}
	if base64.StdEncoding.DecodedLen(len(b64)) > lookUploadMaxImage+3 {
		return nil, lookUploadRefusal(http.StatusRequestEntityTooLarge, "too_large", i18n.Args{"mb": lookUploadMaxImage >> 20})
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(b64, "="))
	}
	if err != nil {
		return nil, lookUploadRefusal(http.StatusBadRequest, "not_image")
	}
	if len(raw) > lookUploadMaxImage {
		return nil, lookUploadRefusal(http.StatusRequestEntityTooLarge, "too_large", i18n.Args{"mb": lookUploadMaxImage >> 20})
	}
	return raw, nil
}

func decodeAndNormalizeLook(raw []byte, crop *lookmedia.Crop) ([]lookmedia.Frame, error) {
	anim, err := lookmedia.Decode(raw)
	if err != nil {
		return nil, mapLookMediaErr(err)
	}
	frames, err := lookmedia.Normalize(anim, crop)
	if err != nil {
		return nil, mapLookMediaErr(err)
	}
	return frames, nil
}

func mapLookMediaErr(err error) error {
	switch {
	case errors.Is(err, lookmedia.ErrTooSmall):
		return lookUploadRefusal(http.StatusBadRequest, "too_small", i18n.Args{"px": lookUploadMinSide})
	case errors.Is(err, lookmedia.ErrTooManyPixels):
		return lookUploadRefusal(http.StatusRequestEntityTooLarge, "too_many_pixels")
	case errors.Is(err, lookmedia.ErrTooManyFrames):
		return lookUploadRefusal(http.StatusRequestEntityTooLarge, "too_many_frames")
	case errors.Is(err, lookmedia.ErrAnimationTooLong):
		return lookUploadRefusal(http.StatusBadRequest, "animation_too_long", i18n.Args{"seconds": lookmedia.MaxLoopSeconds})
	case errors.Is(err, lookmedia.ErrBadCrop):
		return lookUploadRefusal(http.StatusBadRequest, "bad_crop", i18n.Args{"px": lookUploadMinSide})
	default:
		return lookUploadRefusal(http.StatusBadRequest, "not_image")
	}
}

// uploadedLookCount counts the packages in personas/ the hub made from uploads.
func (h *Hub) uploadedLookCount() int {
	entries, err := os.ReadDir(h.personasDir())
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), lookUploadIDPrefix) {
			continue
		}
		if raw, err := os.ReadFile(filepath.Join(h.personasDir(), e.Name(), "persona.json")); err == nil && isUploadedManifest(raw) {
			n++
		}
	}
	return n
}

// isUploadedManifest says whether a persona.json is one the hub wrote for an upload.
func isUploadedManifest(raw []byte) bool {
	var m struct {
		Source struct {
			Kind string `json:"kind"`
		} `json:"source"`
	}
	return json.Unmarshal(raw, &m) == nil && m.Source.Kind == lookupload.Kind
}

func (h *Hub) newUploadID() (string, error) {
	for range 8 {
		id := lookUploadIDPrefix + randomHex(4)
		if _, err := os.Lstat(filepath.Join(h.personasDir(), id)); errors.Is(err, os.ErrNotExist) && !extension.ReservedLookID(id) {
			return id, nil
		}
	}
	return "", errors.New("no free look id")
}

// stageUploadedLook writes files into a dot directory beside the packages and validates it with openPersona.
func (h *Hub) stageUploadedLook(id string, files map[string][]byte) (string, error) {
	root := h.personasDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(root, "."+id+".new-")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(tmp)
		}
	}()
	for name, b := range files {
		p := filepath.Join(tmp, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return "", err
		}
	}
	if _, err := openPersona(os.DirFS(tmp), id); err != nil {
		return "", fmt.Errorf("the package made from the upload does not check out: %w", err)
	}
	ok = true
	return tmp, nil
}

// writeUploadedLook writes the package beside the others under a dot name (the hub skips those) and moves it into place
// in one step, so no list ever has half of it.
func (h *Hub) writeUploadedLook(id string, files map[string][]byte) error {
	tmp, err := h.stageUploadedLook(id, files)
	if err != nil {
		return err
	}
	lookSwapMu.Lock()
	err = os.Rename(tmp, filepath.Join(h.personasDir(), id))
	lookSwapMu.Unlock()
	if err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return nil
}

// replaceUploadedLook writes the edited package beside the old one under a dot name, validates it, atomically swaps
// the directories so concurrent readers always see either the old or new package, and deletes the replaced directory.
func (h *Hub) replaceUploadedLook(id string, files map[string][]byte) error {
	tmp, err := h.stageUploadedLook(id, files)
	if err != nil {
		return err
	}
	lookSwapMu.Lock()
	err = swapLookDirs(tmp, filepath.Join(h.personasDir(), id))
	_ = os.RemoveAll(tmp)
	lookSwapMu.Unlock()
	return err
}
