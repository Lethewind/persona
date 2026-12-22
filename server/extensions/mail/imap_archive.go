package mail

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/mailwire"
)

const (
	ArchivePageSize  = 40
	ArchivePageLimit = 5
)

// Archive owns a private working copy of one poll's checkpoint. The caller
// publishes it only after ingest succeeds. Preserve entries for absent folders.
type Archive struct {
	cursors           map[string]json.RawMessage
	list              func(context.Context, ListOptions) (*ListResult, error)
	now               time.Time
	original          string
	rebuild, advanced bool
}

func NewArchive(raw string, list func(context.Context, ListOptions) (*ListResult, error), now time.Time) *Archive {
	a := &Archive{original: raw, list: list, now: now, cursors: make(map[string]json.RawMessage)}
	if raw != "" && (json.Unmarshal([]byte(raw), &a.cursors) != nil || a.cursors == nil) {
		// No reliable checkpoint. Seed each current folder without replaying history.
		a.cursors = make(map[string]json.RawMessage)
		a.rebuild = true
	}
	return a
}

// A wholly unreadable cursor has no per-folder values to retain. Publish its
// replacement only after a complete inventory, or missing folders would look
// like first-time imports on the next poll.
func (a *Archive) Cursor(complete bool) string {
	if !a.advanced || a.rebuild && !complete {
		return a.original
	}
	raw, _ := json.Marshal(a.cursors)
	return string(raw)
}

// The INBOX cursor is {"<account>": uid}, as mail-cursors.json always was. Each other folder uses FolderKey
// in place of the account. Each key also has (absent when zero):
// "<account>#v" the mailbox's UIDVALIDITY, "<account>#e" the identity epoch after a known validity change,
// "<account>#t" the newest archived mail's time (unix seconds), and a hole "<account>#f" < UID < "<account>#h"
// still to archive. The hole is what lies between the old cursor and the newest
// page when more than a page came since (the hub was down, the account failed for a while): it is read page by page
// downwards, more is true until it is filled. A changed UIDVALIDITY means the server numbered the mailbox anew:
// the UIDs kept mean nothing, so it starts again from the newest page, with only mail newer than "<account>#t".
type mailCursor struct {
	top       uint32 // newest UID archived
	validity  uint32 // UIDVALIDITY the UIDs belong to, 0 unknown (a cursor from before it was kept)
	epoch     uint32 // identity generation; 0 retains legacy decimal receipt IDs
	newest    uint32 // newest archived mail's time, unix seconds
	holeFloor uint32 // with holeTop != 0: UIDs holeFloor < uid < holeTop are not archived yet
	holeTop   uint32
}

// The six entries are the historical flat JSON format. Decode each folder
// independently so a corrupt value cannot rewind healthy accounts.
func (st *mailCursor) fields() map[string]*uint32 {
	return map[string]*uint32{"": &st.top, "#v": &st.validity, "#e": &st.epoch, "#t": &st.newest, "#f": &st.holeFloor, "#h": &st.holeTop}
}

func (a *Archive) load(key string) (mailCursor, bool) {
	var st mailCursor
	invalid := a.rebuild
	for suffix, value := range st.fields() {
		if raw, ok := a.cursors[key+suffix]; ok && (string(raw) == "null" || json.Unmarshal(raw, value) != nil) {
			invalid = true
		}
	}
	if _, ok := a.cursors[key]; !ok && st != (mailCursor{}) {
		invalid = true
	}
	if st.holeTop == 0 {
		invalid = invalid || st.holeFloor != 0
	} else {
		invalid = invalid || st.holeFloor == 0 || st.holeFloor >= st.holeTop || st.holeTop > st.top
	}
	return st, invalid
}

func (a *Archive) store(key string, st mailCursor) {
	for suffix, v := range st.fields() {
		if suffix != "" && *v == 0 {
			delete(a.cursors, key+suffix)
		} else {
			a.cursors[key+suffix], _ = json.Marshal(*v)
		}
	}
}

// UIDValidity ties a follow-up body read to the generation of its summary.
func (a *Archive) UIDValidity(account MailAccountID, box string) uint32 {
	st, _ := a.load(FolderKey(account, box))
	return st.validity
}

// ReadFolder stages at most five pages for this folder. Never combine
// summaries from two known generations, including across a reconnect.
func (a *Archive) ReadFolder(ctx context.Context, account MailAccountID, box string) (mailwire.ArchivePage, error) {
	var result mailwire.ArchivePage
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if account == "" {
		return result, errors.New("mail: archive requires a single account")
	}
	key := FolderKey(account, box)
	st, invalid := a.load(key)
	before := st
	if st.epoch != 0 && st.validity == 0 {
		return result, errors.New("mail archive identity epoch has no known validity")
	}
	list := func(before uint32) (*ListResult, error) {
		page, err := a.list(ctx, ListOptions{AccountID: account, Mailbox: box, Limit: ArchivePageSize, BeforeUID: before})
		if err == nil && page.HasMore && (page.NextBeforeUID == 0 || before != 0 && page.NextBeforeUID >= before) {
			return nil, errors.New("mail: invalid page boundary")
		}
		return page, err
	}
	res, err := list(0)
	if canceled := ctx.Err(); canceled != nil {
		return result, canceled
	}
	if err != nil {
		result.FirstErr = err
		return result, nil
	}
	// Expunging the highest message can lower the maximum visible UID,
	// but it cannot move UIDNEXT back past a valid checkpoint.
	invalid = invalid || res.UIDNext != 0 && st.top >= res.UIDNext
	changed := st.validity != 0 && res.UIDValidity != 0 && st.validity != res.UIDValidity
	// Without a date fence we cannot distinguish a replay from a new
	// arrival after a reset. Seed only the high-water mark in that case.
	seed := (invalid || changed) && st.newest == 0
	var after time.Time
	if changed {
		if st.epoch == ^uint32(0) {
			return result, errors.New("mail archive identity epoch exhausted")
		}
		st.epoch++
	}
	if changed || invalid {
		if st.newest != 0 {
			after = time.Unix(int64(st.newest), 0)
		}
		st.top, st.holeFloor, st.holeTop = 0, 0, 0
	}
	if res.UIDValidity != 0 {
		st.validity = res.UIDValidity
	}
	take := func(m MailSummary) {
		at, _ := time.Parse(time.RFC3339, m.Date)
		if !after.IsZero() && !at.After(after) {
			return
		}
		// Clamped to now: a mail dated in the future would otherwise hide everything until then after a renumbering.
		if t := min(at.Unix(), a.now.Unix()); t > 0 && uint32(t) > st.newest {
			st.newest = uint32(t)
		}
		if seed {
			return
		}
		id := fmt.Sprint(m.UID)
		if st.epoch != 0 {
			id = fmt.Sprintf("v%d-e%d:%d", st.validity, st.epoch, m.UID)
		}
		if key != account.String() {
			id = key + ":" + id
		}
		result.Messages = append(result.Messages, mailwire.ArchiveMessage{Summary: m, Receipt: id})
	}
	// Below the newest page, the hole page by page, at most ArchivePageLimit pages in all.
	pages := 1

	fill := func() {
		for ; st.holeTop != 0 && pages < ArchivePageLimit; pages++ {
			if ctx.Err() != nil {
				return
			}
			page, err := list(st.holeTop)
			if err != nil || page.UIDValidity != 0 && page.UIDValidity != st.validity {
				result.GapErr = err
				if result.GapErr == nil {
					result.GapErr = errors.New("mail: inconsistent archive page")
				}
				pages = ArchivePageLimit // read again next time; a renumbering in between is seen on the newest page then
				return
			}
			for _, m := range page.Messages {
				if m.UID > st.holeFloor && m.UID < st.holeTop {
					take(m)
				}
			}
			if pageReaches(page, st.holeFloor) {
				st.holeFloor, st.holeTop = 0, 0
			} else {
				st.holeTop = page.NextBeforeUID
			}
		}
	}
	// An open hole first: the newest page may only be taken once it is filled, else it would open a second one.
	fill()
	if reached := pageReaches(res, st.top); st.holeTop == 0 || reached {
		top := st.top
		for _, m := range res.Messages {
			if m.UID > st.top {
				take(m)
				top = max(top, m.UID)
			}
		}
		if st.top > 0 && !reached {
			st.holeFloor, st.holeTop = st.top, res.NextBeforeUID
			// When every message on the newest page was expunged between search
			// and fetch, advance top to holeTop so the cursor stays valid.
			top = max(top, res.NextBeforeUID)
		}
		st.top = top
	}
	fill() // the hole the newest page left, with the pages still left
	if err := ctx.Err(); err != nil {
		return mailwire.ArchivePage{}, err
	}
	slices.SortFunc(result.Messages, func(a, b mailwire.ArchiveMessage) int { return cmp.Compare(a.Summary.UID, b.Summary.UID) })
	result.More = st.holeTop != 0
	if _, exists := a.cursors[key]; invalid || !exists || st != before {
		a.advanced = true
		a.store(key, st)
	}
	return result, nil
}

// pageReaches says a page (newest first, down from its before_uid) holds every UID above floor up to it.
func pageReaches(page *ListResult, floor uint32) bool {
	return !page.HasMore || page.NextBeforeUID-1 <= floor
}
