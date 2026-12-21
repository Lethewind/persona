package kbtools

import (
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/kb"
)

// kbGetKinds are kb_get's kinds; kbGetSingular maps singular names onto them (#36517).
var kbGetKinds = []string{kb.KindProject, kb.KindChat, kb.KindPerson, kb.KindDoc, kb.KindMeeting, kb.KindEvent, kb.KindRecording, kb.KindTopic}

var kbGetSingular = map[string]string{
	"project": kb.KindProject, "chat": kb.KindChat, "person": kb.KindPerson, "doc": kb.KindDoc, "document": kb.KindDoc,
	"meeting": kb.KindMeeting, "event": kb.KindEvent, "recording": kb.KindRecording, "topic": kb.KindTopic,
}

// kbGetFileSections are the entity files whose name says which kb_get section the model wanted.
var kbGetFileSections = map[string]string{"summary.md": "summary", "meta.json": "meta", "log.md": "log", "memory.jsonl": "memory"}

var errKBGetKind = errors.New(`kind is required: one of ` + strings.Join(kbGetKinds, ", ") +
	`. For a kb_search path such as chats/<id>/summary.md send kind "chats" and id "<id>" (section "summary")`)

// kbGetRef reads a kb_get reference the way the model sends it (#36517): kb_search prints entities as paths, so a
// kind/id[/file] path in id (or in path) with no kind names the kind, the id and, through the file, the section;
// a singular kind is its plural. A kind that is still empty is refused with the kinds and an example. Any other
// kind passes through, so the engine keeps refusing an unknown one as before.
func kbGetRef(kind, id, path, section string) (string, string, string, error) {
	kind = strings.TrimSpace(kind)
	if plural, ok := kbGetSingular[strings.ToLower(kind)]; ok {
		kind = plural
	}
	ref := strings.TrimSpace(id)
	if ref == "" {
		ref = strings.TrimSpace(path)
	}
	if strings.HasPrefix(ref, "[") {
		if _, rest, ok := strings.Cut(ref, "] "); ok { // kb_search's "[original] chats/<id>/summary.md"
			ref = strings.TrimSpace(rest)
		}
	}
	if strings.Contains(ref, "/") {
		parts := strings.Split(strings.Trim(ref, "/"), "/")
		for i := 0; i+1 < len(parts); i++ {
			k := parts[i]
			if plural, ok := kbGetSingular[k]; ok {
				k = plural
			}
			if !slices.Contains(kbGetKinds, k) || kind != "" && kind != k || parts[i+1] == "" {
				continue
			}
			kind, ref = k, parts[i+1]
			if section == "" && i+2 < len(parts) {
				section = kbGetFileSections[parts[len(parts)-1]]
			}
			break
		}
	}
	if kind == "" {
		return "", "", "", errKBGetKind
	}
	return kind, ref, section, nil
}
