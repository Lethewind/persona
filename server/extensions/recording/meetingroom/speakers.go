package meetingroom

// Speaker roster state vocabulary (kbwire/speakers.go).
type SpeakerState = string

const (
	SpeakerWaiting SpeakerState = "waiting"
	SpeakerReady   SpeakerState = "ready"
	SpeakerFailed  SpeakerState = "failed"
	SpeakerCleared SpeakerState = "cleared"
)

// SpeakerSource is where a speaker roster came from.
type SpeakerSource = string

const (
	SpeakerSourceHub       SpeakerSource = "hub"
	SpeakerSourceExtension SpeakerSource = "extension"
)

// SpeakerRole is the roster role hint.
type SpeakerRole = string

const (
	SpeakerRoleOwner   SpeakerRole = "owner"
	SpeakerRoleOther   SpeakerRole = "other"
	SpeakerRoleUnknown SpeakerRole = "unknown"
)

// speakerPerson is one projected speaker.
type speakerPerson struct {
	ID   string
	Name string
	Role SpeakerRole
}

// SpeakerPerson is the exported alias.
type SpeakerPerson = speakerPerson

// speakerProjection is the detail speakers projection the apps read. The
// fields mirror DetailSpeakers; the host maps its persisted shape onto this.
type speakerProjection struct {
	Rev        int64
	State      SpeakerState
	Reason     string
	Quality    float64
	Source     SpeakerSource
	Done       *float64
	End        *float64
	People     []speakerPerson
	Candidates []string
	Trimmed    bool
}

// SpeakerProjection is the exported alias.
type SpeakerProjection = speakerProjection

// SpeakerEditOp is one speaker rename/merge edit.
type speakerEditOp struct {
	Kind string
	From string
	To   string
}

// SpeakerEditOp is the exported alias.
type SpeakerEditOp = speakerEditOp

// SpeakersStale/cleared codes mirror writeSpeakerError mapping.
const (
	CodeSpeakersStale   = "speakers_stale"
	CodeSpeakersCleared = "speakers_cleared"
	CodeBadSpeakers     = "bad_speakers"
)

// ValidateSpeakerRev rejects negative revisions (the route returns 400
// bad_speakers).
func ValidateSpeakerRev(rev int64) error {
	if rev < 0 {
		return ErrInvalidRequest
	}
	return nil
}

// SpeakerEdit applies a rename map to a projection's people. It returns the
// number of people changed and the inverse ops the host persists for undo.
func ApplySpeakerEdits(p *speakerProjection, ops []SpeakerEditOp) ([]SpeakerEditOp, int) {
	var undo []SpeakerEditOp
	changed := 0
	byID := map[string]*speakerPerson{}
	for i := range p.People {
		byID[p.People[i].ID] = &p.People[i]
	}
	for _, op := range ops {
		if op.Kind != "rename" {
			continue
		}
		if person, ok := byID[op.From]; ok && person.Name != op.To {
			undo = append(undo, SpeakerEditOp{Kind: "rename", From: op.From, To: person.Name})
			person.Name = op.To
			changed++
		}
	}
	return undo, changed
}
