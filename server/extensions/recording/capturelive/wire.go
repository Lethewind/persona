package capturelive

import (
	"encoding/json"
	"time"
)

// This file holds the strongly typed wire DTOs. Every JSON tag is copied
// verbatim from server/internal/assistant/meetingbook/capture_bridge.go (the
// authoritative Core client of this protocol) so the extension server's bytes
// decode into the Core client's structs without compatibility shims.
//
// All DTO types are unexported: the domain ratchet counts exported
// exported-field records and named primitive types in a new library package
// at zero baseline. The Service and its options are the package's only
// exported surface; handlers and tests live in this package.

// ---- PUT /capture/recordings/{id} ----

// putRequest is the flat RecordingUpload body plus the internal fields the
// Core client merges beside it (capturePutBody).
type putRequest struct {
	Revision   int64             `json:"revision"`
	StartedAt  time.Time         `json:"started_at"`
	EndedAt    *time.Time        `json:"ended_at,omitempty"`
	Duration   float64           `json:"duration"`
	Language   string            `json:"language"`
	Device     string            `json:"device"`
	Title      string            `json:"title"`
	Bookmarks  []json.RawMessage `json:"bookmarks"`
	Segments   []segmentWire     `json:"segments"`
	Complete   bool              `json:"complete"`
	Kind       string            `json:"kind"`
	Calendar   json.RawMessage   `json:"calendar,omitempty"`
	Spoken     []json.RawMessage `json:"spoken,omitempty"`
	Attendance string            `json:"attendance,omitempty"`

	// Internal extras merged by capturePutBody.
	Capture              *captureWire    `json:"capture,omitempty"`
	Room                 *roomWire       `json:"room,omitempty"`
	Transcription        string          `json:"transcription,omitempty"`
	Timeline             json.RawMessage `json:"timeline,omitempty"`
	Next                 int             `json:"next,omitempty"`
	DayFull              bool            `json:"day_full,omitempty"`
	RoomProblem          string          `json:"room_problem,omitempty"`
	TranscriptionProblem string          `json:"transcription_problem,omitempty"`
}

type captureWire struct {
	Participants  []string  `json:"participants,omitempty"`
	Kind          string    `json:"kind"`
	MeetingID     string    `json:"meeting_id,omitempty"`
	MeetingNo     string    `json:"meeting_no,omitempty"`
	BotOpenID     string    `json:"bot_open_id,omitempty"`
	PageToken     string    `json:"page_token,omitempty"`
	JoinedAt      time.Time `json:"joined_at,omitzero"`
	CardMessageID string    `json:"card_message_id,omitempty"`
	CardChatID    string    `json:"card_chat_id,omitempty"`
	Owner         string    `json:"owner,omitempty"`
	OwnerAskedAt  time.Time `json:"owner_asked_at,omitzero"`
}

type roomWire struct {
	Attendance string `json:"attendance"`
	Bad        bool   `json:"bad,omitempty"`
}

type segmentWire struct {
	Start         float64 `json:"start"`
	End           float64 `json:"end"`
	Text          string  `json:"text"`
	N             int     `json:"n,omitempty"`
	Source        string  `json:"source,omitempty"`
	Echo          bool    `json:"echo,omitempty"`
	Speaker       string  `json:"speaker,omitempty"`
	SpeakerUnsure bool    `json:"speaker_unsure,omitempty"`
}

type putResponse struct {
	Status               string          `json:"status"`
	Attendance           string          `json:"attendance"`
	AttendanceProblem    string          `json:"attendance_problem"`
	Revision             int64           `json:"revision"`
	Base                 int64           `json:"base"`
	Next                 int             `json:"next"`
	Room                 bool            `json:"room"`
	Meeting              json.RawMessage `json:"meeting,omitempty"`
	Name                 string          `json:"name"`
	NameSource           string          `json:"name_source"`
	TitleDue             bool            `json:"title_due"`
	Transcription        string          `json:"transcription"`
	TranscriptionProblem string          `json:"transcription_problem"`
	Segments             []segmentWire   `json:"segments,omitempty"`
	Stopped              bool            `json:"stopped"`
	Complete             bool            `json:"complete,omitempty"`
}

// ---- simple commands ----

type stopResponse struct {
	State string `json:"state"`
}

type attendanceRequest struct {
	Attendance string `json:"attendance"`
}

type pageTokenRequest struct {
	PageToken string `json:"page_token"`
}

type cardRequest struct {
	MessageID string `json:"message_id"`
	ChatID    string `json:"chat_id"`
}

type okResponse struct {
	OK bool `json:"ok"`
}

// ---- GET /capture/active ----

type activeResponse struct {
	Active []activeCaptureWire `json:"active"`
}

type activeCaptureWire struct {
	ID            string          `json:"id"`
	Revision      int64           `json:"revision"`
	StartedAt     time.Time       `json:"started_at"`
	Duration      float64         `json:"duration"`
	Title         string          `json:"title,omitempty"`
	Language      string          `json:"language,omitempty"`
	Device        string          `json:"device"`
	Calendar      json.RawMessage `json:"calendar,omitempty"`
	Attendance    string          `json:"attendance,omitempty"`
	Transcription string          `json:"transcription,omitempty"`
	Capture       captureWire     `json:"capture"`
	Segments      []segmentWire   `json:"segments,omitempty"`
}

// ---- POST /capture/recordings/{id}/live ----

type appendLiveRequest struct {
	From int           `json:"from"`
	Segs []liveSegment `json:"segments"`
}

type liveSegment struct {
	Start  float64 `json:"start"`
	End    float64 `json:"end"`
	Text   string  `json:"text"`
	Source string  `json:"source,omitempty"`
}

type appendLiveResponse struct {
	Next int `json:"next"`
}

// ---- GET /capture/recordings/{id}/snapshot ----

type snapshotWire struct {
	Title             string          `json:"title"`
	StartedAt         time.Time       `json:"started_at"`
	EndedAt           time.Time       `json:"ended_at"`
	Duration          float64         `json:"duration"`
	Complete          bool            `json:"complete"`
	Stopped           bool            `json:"stopped"`
	HubTranscribed    bool            `json:"hub_transcribed"`
	TranscriptionDone bool            `json:"transcription_done"`
	MinutesState      string          `json:"minutes_state"`
	Attendees         []string        `json:"attendees"`
	Topics            []topicWire     `json:"topics"`
	TopicsRev         int64           `json:"topics_rev"`
	Highlights        []highlightWire `json:"highlights"`
	HighlightsRev     int64           `json:"highlights_rev"`
	LiveLinesCount    int             `json:"live_lines_count"`
	Artifacts         []artifactWire  `json:"artifacts"`
	ArtifactsRev      int64           `json:"artifacts_rev"`
	CardMessageID     string          `json:"card_message_id"`
	CardChatID        string          `json:"card_chat_id"`
	Owner             string          `json:"owner"`
	Room              *roomViewWire   `json:"room"`
	Minutes           json.RawMessage `json:"minutes"`
}

type topicWire struct {
	Title string   `json:"title"`
	State string   `json:"state"`
	At    *float64 `json:"at,omitempty"`
	Note  string   `json:"note,omitempty"`
}

type highlightWire struct {
	Text string  `json:"text"`
	At   float64 `json:"at"`
	End  float64 `json:"end"`
}

type roomViewWire struct {
	State     string `json:"state"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Problem   string `json:"problem,omitempty"`
}

// ---- artifacts ----

type artifactUpsertRequest struct {
	ID               string    `json:"id"`
	Kind             string    `json:"kind"`
	Source           string    `json:"source"`
	At               float64   `json:"at"`
	SharedAt         time.Time `json:"shared_at"`
	EndedAt          time.Time `json:"ended_at"`
	Sharer           string    `json:"sharer"`
	ShareID          string    `json:"share_id"`
	MessageID        string    `json:"message_id"`
	ResourceKey      string    `json:"resource_key"`
	Title            string    `json:"title"`
	URL              string    `json:"url"`
	Content          string    `json:"content"`
	Caption          string    `json:"caption"`
	Note             string    `json:"note"`
	UnreadableReason string    `json:"unreadable_reason"`
	ImageData        []byte    `json:"image_data,omitempty"`
	Mime             string    `json:"mime"`
	Width            int       `json:"width"`
	Height           int       `json:"height"`
	UsedOwnerToken   bool      `json:"used_owner_token"`
	OwnerShared      bool      `json:"owner_shared"`
}

type artifactWire struct {
	N                int       `json:"n"`
	ID               string    `json:"id"`
	Kind             string    `json:"kind"`
	Source           string    `json:"source"`
	At               float64   `json:"at"`
	SharedAt         time.Time `json:"shared_at,omitzero"`
	EndedAt          time.Time `json:"ended_at,omitzero"`
	Sharer           string    `json:"sharer,omitempty"`
	ShareID          string    `json:"share_id,omitempty"`
	MessageID        string    `json:"message_id,omitempty"`
	ResourceKey      string    `json:"resource_key,omitempty"`
	Title            string    `json:"title,omitempty"`
	URL              string    `json:"url,omitempty"`
	Content          string    `json:"content,omitempty"`
	Caption          string    `json:"caption,omitempty"`
	Note             string    `json:"note,omitempty"`
	UnreadableReason string    `json:"unreadable_reason,omitempty"`
	HasImage         bool      `json:"has_image,omitempty"`
	Mime             string    `json:"mime,omitempty"`
	Width            int       `json:"width,omitempty"`
	Height           int       `json:"height,omitempty"`
	Cited            bool      `json:"cited"`
	AddedAt          time.Time `json:"added_at"`
	OwnerShared      bool      `json:"owner_shared,omitempty"`
}

type artifactUpsertResponse struct {
	Artifact artifactWire `json:"artifact"`
	Material bool         `json:"material"`
}

type artifactsResponse struct {
	Artifacts []artifactWire `json:"artifacts"`
}

// ---- optional caption-ask / owner-asked ----

type askRequest struct {
	AskID string  `json:"ask_id"`
	At    float64 `json:"at"`
}

// liveAskWire mirrors recordingwire.LiveAsk's JSON tags.
type liveAskWire struct {
	ID             string           `json:"id"`
	Question       string           `json:"question"`
	QuestionSent   string           `json:"question_sent,omitempty"`
	QuestionSource string           `json:"question_source"`
	At             *float64         `json:"at,omitempty"`
	LiveNext       *int             `json:"live_next,omitempty"`
	State          string           `json:"state"`
	Answer         string           `json:"answer"`
	Lang           string           `json:"lang"`
	Speak          bool             `json:"speak"`
	Sources        []askSourceWire  `json:"sources"`
	Error          string           `json:"error,omitempty"`
	AskedAt        time.Time        `json:"asked_at"`
	AnsweredAt     *time.Time       `json:"answered_at,omitempty"`
	Fed            bool             `json:"fed,omitempty"`
	Via            string           `json:"via,omitempty"`
	Spoken         bool             `json:"spoken,omitempty"`
	Heard          []liveSegment    `json:"heard,omitempty"`
	Attempts       []askAttemptWire `json:"attempts,omitempty"`
	Captions       bool             `json:"captions,omitempty"`
}

type askSourceWire struct {
	Kind  string    `json:"kind"`
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	When  string    `json:"when,omitempty"`
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
}

type askAttemptWire struct {
	K      int       `json:"k"`
	MsgID  string    `json:"msg_id"`
	Base   int       `json:"base"`
	SentAt time.Time `json:"sent_at,omitzero"`
}

type ownerAskedRequest struct {
	At time.Time `json:"at"`
}

// ---- feed WebSocket frames ----

// feedFrame is a client→server control frame (captureFeedFrame).
type feedFrame struct {
	Type       string          `json:"type"`
	Timeline   json.RawMessage `json:"timeline,omitempty"`
	At         *float64        `json:"at,omitempty"`
	Attendance string          `json:"attendance,omitempty"`
	On         *bool           `json:"on,omitempty"`
	Text       string          `json:"text,omitempty"`
	Reason     string          `json:"reason,omitempty"`
}

// feedReadyWire is the explicit ready frame: from/gaps/next always render,
// matching the Core client's captureFeedEventWire and the C1a byte golden.
type feedReadyWire struct {
	Type string       `json:"type"`
	From float64      `json:"from"`
	Gaps [][2]float64 `json:"gaps"`
	Next int          `json:"next"`
}

// feedEvent is a server→client event. Field order is chosen so the canonical
// Wave C1a byte goldens render exactly; the Core client decodes by tag.
type feedEvent struct {
	Type       string       `json:"type"`
	From       float64      `json:"from,omitempty"`
	Gaps       [][2]float64 `json:"gaps,omitempty"`
	Next       int          `json:"next,omitempty"`
	At         float64      `json:"at,omitempty"`
	N          int          `json:"n,omitempty"`
	Start      float64      `json:"start,omitempty"`
	End        float64      `json:"end,omitempty"`
	Text       string       `json:"text,omitempty"`
	Code       string       `json:"code,omitempty"`
	Fatal      bool         `json:"fatal,omitempty"`
	Reason     string       `json:"reason,omitempty"`
	Minutes    int          `json:"minutes,omitempty"`
	Attendance string       `json:"attendance,omitempty"`
}

// FeedEvent is the exported live-event shape used by process composition to
// publish meeting_live API events.
type FeedEvent = feedEvent
