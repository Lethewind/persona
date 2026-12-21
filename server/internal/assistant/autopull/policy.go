package autopull

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExternalOrRiskPhrase flags unstarted to-dos whose title, notes, brief, or
// supervision criteria explicitly require outbound/external human communication,
// production releases, spending, or P0/manual approval so unattended autopull fails
// closed and leaves them to the owner.
var ExternalOrRiskPhrase = lazyre.New(`(?i)(?:` +
	`\b(?:send\s+(?:a\s+|an\s+)?(?:message|email|mail|reply|notice|announcement|dm)|` +
	`reply\s+to\b|email\s+(?:the\s+)?(?:user|client|customer|team|partner|vendor)|` +
	`contact\s+(?:the\s+)?(?:client|customer|partner|vendor|team)|` +
	`external\s+(?:collab(?:oration)?|partner|reply|review|approval|comms?|communication)|` +
	`awaiting\s+(?:external|reply|response|approval|sign[- ]?off)|` +
	`waiting\s+(?:for|on)\s+(?:external|reply|response|approval|user|owner)|` +
	`prod(?:uction)?\s+(?:deploy(?:ment)?|release|rollout|push|cutover|migration)|` +
	`deploy\s+to\s+prod(?:uction)?|` +
	`release\s+to\s+prod(?:uction)?|` +
	`p0\s*(?:approval|gate|only|sign[- ]?off)|` +
	`requires?\s+p0(?:\s+(?:approval|gate|sign[- ]?off|review))?|` +
	`manual\s+approval|(?:owner|user|human)\s+approval|` +
	`needs?\s+(?:owner|user|manual|human)\s+approval)\b|` +
	`发消息|对外发言|对外沟通|外部协作|等待外部|等外部回复|等待回复|联系客户|回复客户|发邮件|` + // i18n-ignore: fail-closed unattended task classifier
	`生产发布|生产部署|上线发布|发布上线|正式发布|推上生产|提审|发版|` + // i18n-ignore: fail-closed unattended task classifier
	`购买|付费|续费|充值|人工审批)`) // i18n-ignore: fail-closed unattended task classifier

// AutonomousRiskPhrase is ExternalOrRiskPhrase narrowed for the autonomous tier, where the owner has handed routine
// development, releases and messages to the Agents: it no longer stops a to-do that mentions a release, a deployment
// or a message to send. It still stops one that needs the owner's money (buying, paying, renewing, topping up,
// billing, a subscription), the owner's approval, the owner in person (a physical login, a second factor, a
// password, an unlock), or a party that has not answered yet (awaiting / waiting on external, reply, approval).
var AutonomousRiskPhrase = lazyre.New(`(?i)(?:` +
	`\b(?:purchas(?:e|es|ed|ing)|pay(?:s|ing|ment|ments)?|paid|billing|charge[sd]?|subscriptions?|` +
	`buy(?:s|ing)?|bought|renew(?:s|ed|ing|als?)?|top(?:s|ped|ping)?[- ]?ups?|` +
	`manual\s+approval|(?:owner|user|human)\s+approval|needs?\s+(?:owner|user|manual|human)\s+approval|` +
	`p0\s*(?:approval|gate|sign[- ]?off)|requires?\s+p0|` +
	`physical\s+login|2fa|two[- ]factor|passwords?|unlock(?:s|ed|ing)?|` +
	`awaiting\s+(?:external|reply|response|approval|sign[- ]?off)|` +
	`waiting\s+(?:for|on)\s+(?:external|reply|response|approval|user|owner))\b|` +
	`购买|付费|续费|充值|支付|付款|人工审批|物理登录|二步验证|两步验证|双重验证|密码|解锁|` + // i18n-ignore: fail-closed unattended task classifier
	`等待外部|等外部回复|等待回复)`) // i18n-ignore: fail-closed unattended task classifier

// RiskPhraseForPolicy is the phrase guard of an orchestration policy: AutonomousRiskPhrase under autonomous, else
// ExternalOrRiskPhrase, so guided and model_led keep exactly the list they had.
func RiskPhraseForPolicy(policy string) *lazyre.Regexp {
	if settings.IsAutonomousOrchestration(policy) {
		return AutonomousRiskPhrase
	}
	return ExternalOrRiskPhrase
}

// MatchesRiskPhrase reports whether any of texts trips the phrase guard of policy (RiskPhraseForPolicy).
func MatchesRiskPhrase(policy string, texts ...string) bool {
	re := RiskPhraseForPolicy(policy)
	for _, text := range texts {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// WithinRecentWindow reports whether at falls within window before now,
// tolerating small cross-node clock skew (at ahead of now by <= ClockSkewTolerance).
// A zero timestamp never counts as active so missing metadata cannot permanently lock autopull.
func WithinRecentWindow(at, now time.Time, window time.Duration) bool {
	if at.IsZero() {
		return false
	}
	if now.Before(at) {
		return at.Sub(now) <= ClockSkewTolerance
	}
	return now.Sub(at) < window
}

// HasReplenishMarker reports whether notes carries the [autopull:replenish] provenance tag.
func HasReplenishMarker(notes string) bool {
	return strings.Contains(strings.ToLower(notes), ReplenishMarker)
}

// AppendReplenishMarker ensures [autopull:replenish] is present in notes without duplicating it.
func AppendReplenishMarker(notes string) string {
	trimmed := strings.TrimSpace(notes)
	if HasReplenishMarker(trimmed) {
		return trimmed
	}
	if trimmed == "" {
		return ReplenishMarker
	}
	return trimmed + "\n" + ReplenishMarker
}

// CategoryBlocked reports whether a todo category is ineligible for unattended autopull.
func CategoryBlocked(categoryID string) bool {
	switch strings.ToLower(strings.TrimSpace(categoryID)) {
	case "external", "outbound", "release", "production", "p0", "blocked", "waiting", "personal":
		return true
	}
	return false
}

// SupervisionAllowsIdle reports whether auto_supervision_mode permits opt-in
// ready-todo idle-direction autopull ("all" or "outcomes"). "off" and unknown
// values fail closed.
func SupervisionAllowsIdle(mode string) bool {
	return mode == "all" || mode == "outcomes"
}

// SupervisionAllowsReplenish reports whether auto_supervision_mode permits opt-in
// proactive low-watermark repository replenishment (strictly "all").
func SupervisionAllowsReplenish(mode string) bool {
	return mode == "all"
}

// boundTarget represents one real code directory or explicit catalog repository bound to a direction.
type boundTarget struct {
	machine string
	label   string
	isDir   bool
}

// BoundRepos holds the deduplicated, deterministically sorted code targets bound to a direction.
type BoundRepos struct {
	targets []boundTarget
}

// HasBoundRepo reports whether at least one valid code directory or explicit catalog repository is bound.
func (r BoundRepos) HasBoundRepo() bool {
	return len(r.targets) > 0
}

// Count returns the number of bound repository/code directory targets.
func (r BoundRepos) Count() int {
	return len(r.targets)
}

// HasReachableHeadroom checks whether at least one unpinned target or pinned-machine directory has headroom.
func (r BoundRepos) HasReachableHeadroom(canonical func(string) string, headroomByMachine map[string]bool) bool {
	return r.firstReachable(canonical, headroomByMachine) >= 0
}

func (r BoundRepos) firstReachable(canonical func(string) string, headroomByMachine map[string]bool) int {
	return slices.IndexFunc(r.targets, func(t boundTarget) bool {
		if !t.isDir || t.machine == "" {
			return true
		}
		m := t.machine
		if canonical != nil {
			m = canonical(m)
		}
		return headroomByMachine[m]
	})
}

// sort deterministically orders code directories before catalog URLs, then lexicographically by label.
func (r *BoundRepos) sort() {
	slices.SortFunc(r.targets, func(a, b boundTarget) int {
		if a.isDir != b.isDir {
			if a.isDir {
				return -1
			}
			return 1
		}
		return strings.Compare(a.label, b.label)
	})
}

// ParseProjectDir validates a KB project code directory ("<machine>:<path>" or "<path>")
// and rejects blank, root, relative, URL/UNC, dot/tilde-only, traversal, or internal .persona directories.
func ParseProjectDir(raw string) (machine, path string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n\t\x00") {
		return "", "", false
	}
	path = raw
	if idx := strings.IndexByte(raw, ':'); idx > 1 {
		prefix := raw[:idx]
		if !strings.ContainsAny(prefix, `/\ `) {
			machine = prefix
			path = strings.TrimSpace(raw[idx+1:])
		}
	}
	if path == "" || strings.HasPrefix(path, "//") || strings.HasPrefix(path, `\\`) {
		return "", "", false
	}
	var rest string
	switch {
	case strings.HasPrefix(path, "~/"):
		rest = path[2:]
	case strings.HasPrefix(path, "/"):
		rest = path[1:]
	case len(path) >= 3 &&
		((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) &&
		path[1] == ':' && (path[2] == '\\' || path[2] == '/'):
		rest = path[3:]
	default:
		return "", "", false
	}
	realSegs := 0
	for _, seg := range strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." || strings.EqualFold(seg, ".persona") {
			return "", "", false
		}
		if seg == "." || seg == "~" {
			continue
		}
		realSegs++
	}
	if realSegs == 0 {
		return "", "", false
	}
	return machine, path, true
}

// ResolveKBProject follows merged KB project redirects and returns nil for ignored, done, paused, or cyclical slugs.
func ResolveKBProject(e *kb.Engine, slug string) *kb.Project {
	slug = strings.TrimSpace(slug)
	if e == nil || slug == "" {
		return nil
	}
	lookup := func(id string) (*kb.Project, bool) {
		p, ok := e.Store.Project(id)
		if !ok || p.Slug != id {
			return nil, false
		}
		return p, true
	}
	p, ok := lookup(slug)
	seen := map[string]bool{}
	for ok && p != nil && p.Status == "merged" && strings.TrimSpace(p.MergedInto) != "" {
		if seen[p.Slug] {
			return nil
		}
		seen[p.Slug] = true
		p, ok = lookup(strings.TrimSpace(p.MergedInto))
	}
	if !ok || p == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(p.Status)) {
	case "ignored", "done", "paused":
		return nil
	}
	return p
}

// DirectionLessons returns up to ReplenishMaxLessons recent live task lessons from a KB project.
func DirectionLessons(e *kb.Engine, projectSlug string) []string {
	p := ResolveKBProject(e, projectSlug)
	if p == nil {
		return nil
	}
	lessons := e.ProjectLessons(p.Slug)
	out := make([]string, 0, ReplenishMaxLessons)
	for _, rec := range lessons.Live {
		text := SafeText(rec.Conclusion, 140)
		if text == "" {
			continue
		}
		if kind := SafeText(rec.Kind, 32); kind != "" {
			out = append(out, fmt.Sprintf("[%s] %s", kind, text))
		} else {
			out = append(out, text)
		}
		if len(out) >= ReplenishMaxLessons {
			break
		}
	}
	return out
}

// CollectBoundRepos combines validated KB project code directories and explicit non-removed catalog repositories.
func CollectBoundRepos(e *kb.Engine, projectSlug string, repoRows []repository.TaskRepository, catalogOK bool, catalog repository.Catalog) BoundRepos {
	var out BoundRepos
	seen := map[string]bool{}
	addTarget := func(t boundTarget) {
		key := strings.ToLower(t.label)
		if t.label == "" || seen[key] {
			return
		}
		seen[key] = true
		out.targets = append(out.targets, t)
	}
	if e != nil && projectSlug != "" {
		if p := ResolveKBProject(e, projectSlug); p != nil {
			for _, rawDir := range p.Dirs {
				machine, path, valid := ParseProjectDir(rawDir)
				if !valid {
					continue
				}
				label := path
				if machine != "" {
					label = machine + ":" + path
				}
				addTarget(boundTarget{machine: machine, label: label, isDir: true})
			}
		}
	}
	if len(repoRows) > 0 && catalogOK {
		for _, row := range repoRows {
			if row.BindingOrigin == repository.RepositoryBindingLink ||
				strings.HasPrefix(row.RepoID, "linked_") ||
				row.CatalogState == "removed" ||
				repository.CatalogState(row, catalog) == "removed" {
				continue
			}
			target := strings.TrimSpace(cmp.Or(row.SourceSnapshot.Identity.CanonicalURL, row.SourceSnapshot.Identity.Path))
			if target == "" {
				continue
			}
			addTarget(boundTarget{label: target, isDir: false})
		}
	}
	out.sort()
	return out
}

// QualityRecord captures the quality-backoff signals for one direction to-do.
type QualityRecord struct {
	id                   string
	landed               bool
	marked               bool
	rejected             bool
	cancelledAt          *time.Time
	doneAt               *time.Time
	supervisionUpdatedAt time.Time
	updatedAt            time.Time
	createdAt            time.Time
}

// NewQualityRecord constructs an encapsulated QualityRecord for replenishment quality evaluation.
func NewQualityRecord(id string, landed, marked, rejected bool, cancelledAt, doneAt *time.Time, supervisionUpdatedAt, updatedAt, createdAt time.Time) QualityRecord {
	return QualityRecord{
		id:                   id,
		landed:               landed,
		marked:               marked,
		rejected:             rejected,
		cancelledAt:          cancelledAt,
		doneAt:               doneAt,
		supervisionUpdatedAt: supervisionUpdatedAt,
		updatedAt:            updatedAt,
		createdAt:            createdAt,
	}
}

// QualityState is the computed replenishment cooldown and quality-backoff state for one direction.
type QualityState struct {
	lastWakeAt        time.Time
	effectiveCooldown time.Duration
	inCooldown        bool
	cooldownUntil     time.Time
	backoffActive     bool
	consecutiveBad    int
	reason            string
}

// LastWakeAt returns the direction's last replenishment wake timestamp.
func (q QualityState) LastWakeAt() time.Time { return q.lastWakeAt }

// EffectiveCooldown returns the current replenishment cooldown duration (base or backed-off).
func (q QualityState) EffectiveCooldown() time.Duration { return q.effectiveCooldown }

// InCooldown reports whether the direction is currently inside replenishment cooldown.
func (q QualityState) InCooldown() bool { return q.inCooldown }

// CooldownUntil returns the UTC timestamp when the current cooldown expires.
func (q QualityState) CooldownUntil() time.Time { return q.cooldownUntil }

// BackoffActive reports whether exponential quality backoff is currently blocking replenishment.
func (q QualityState) BackoffActive() bool { return q.backoffActive }

// ConsecutiveBad returns the consecutive rejected/stalled auto-replenished to-do count.
func (q QualityState) ConsecutiveBad() int { return q.consecutiveBad }

// Reason returns the human-readable quality-backoff explanation when streak >= QualityBackoffMinStreak.
func (q QualityState) Reason() string { return q.reason }

// RejectTime picks the most faithful timestamp for a rejected/stalled replenishment to-do,
// using max(supervisionUpdatedAt, updatedAt) when neither cancelledAt nor doneAt is set.
func RejectTime(rec QualityRecord, fallback time.Time) time.Time {
	switch {
	case rec.cancelledAt != nil && !rec.cancelledAt.IsZero():
		return rec.cancelledAt.UTC()
	case rec.doneAt != nil && !rec.doneAt.IsZero():
		return rec.doneAt.UTC()
	}
	var best time.Time
	if !rec.supervisionUpdatedAt.IsZero() {
		best = rec.supervisionUpdatedAt.UTC()
	}
	if !rec.updatedAt.IsZero() && rec.updatedAt.After(best) {
		best = rec.updatedAt.UTC()
	}
	if !best.IsZero() {
		return best
	}
	if !rec.createdAt.IsZero() {
		return rec.createdAt.UTC()
	}
	return fallback.UTC()
}

// FormatDuration formats a cooldown duration cleanly in hours or minutes.
func FormatDuration(d time.Duration) string {
	if d >= time.Hour && d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	if d >= time.Minute {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return d.String()
}

// computeQuality evaluates a direction's replenishment cooldown, exponential quality backoff
// (24h -> 48h -> 96h cap), and natural recovery upon newer landed completions.
func computeQuality(dirState replenishDirState, records []QualityRecord, now time.Time, base time.Duration) QualityState {
	if base <= 0 {
		base = ReplenishBaseCooldown
	}
	trackedIDs := make(map[string]bool, len(dirState.TodoIDs))
	for _, id := range dirState.TodoIDs {
		if id != "" {
			trackedIDs[id] = true
		}
	}

	var latestLandedAt time.Time
	var badEvents []time.Time
	for _, rec := range records {
		if rec.landed {
			if rec.doneAt != nil && rec.doneAt.After(latestLandedAt) {
				latestLandedAt = rec.doneAt.UTC()
			}
			continue
		}
		if !trackedIDs[rec.id] && !rec.marked {
			continue
		}
		if !rec.rejected {
			continue
		}
		badEvents = append(badEvents, RejectTime(rec, now))
	}
	for _, ts := range dirState.DeletedEvents {
		if !ts.IsZero() {
			badEvents = append(badEvents, ts.UTC())
		}
	}

	consecutiveBad := 0
	var latestBadAt time.Time
	for _, evAt := range badEvents {
		if !latestLandedAt.IsZero() && !evAt.After(latestLandedAt) {
			continue
		}
		consecutiveBad++
		if evAt.After(latestBadAt) {
			latestBadAt = evAt
		}
	}

	out := QualityState{
		lastWakeAt:        dirState.LastWakeAt,
		effectiveCooldown: base,
		consecutiveBad:    consecutiveBad,
	}
	if consecutiveBad < QualityBackoffMinStreak {
		if WithinRecentWindow(dirState.LastWakeAt, now, base) {
			out.inCooldown = true
			out.cooldownUntil = dirState.LastWakeAt.Add(base).UTC()
		}
		return out
	}

	shift := min(consecutiveBad-1, 2) // 2 -> 2x (48h), 3+ -> 4x (96h max)
	effective := base << shift
	maxCap := max(base*4, ReplenishMaxCooldown)
	if base < ReplenishBaseCooldown {
		maxCap = base * 4
	}
	if effective > maxCap {
		effective = maxCap
	}
	out.effectiveCooldown = effective

	anchor := dirState.LastWakeAt
	if latestBadAt.After(anchor) {
		anchor = latestBadAt
	}
	if !anchor.IsZero() && WithinRecentWindow(anchor, now, effective) {
		out.backoffActive = true
		out.inCooldown = true
		out.cooldownUntil = anchor.Add(effective).UTC()
	}
	out.reason = fmt.Sprintf(
		"%d consecutive auto-replenished to-dos rejected or stalled without landed progress; replenishment cooldown extended to %s until next completed task",
		consecutiveBad, FormatDuration(effective),
	)
	return out
}

// AccountQuotaActive reports whether a non-AGY account quota limit is currently blocking autopull.
func AccountQuotaActive(reset, recordedAt, now time.Time) bool {
	if !reset.IsZero() {
		if !reset.After(now) {
			return false
		}
		if reset.Sub(now) <= HealthLimitMax && (recordedAt.IsZero() || reset.Sub(recordedAt) <= HealthLimitMax) {
			return true
		}
		// Misread far-future reset (> HealthLimitMax) counts as a record without a reset.
		return WithinRecentWindow(recordedAt, now, UsageLimitWindow)
	}
	return WithinRecentWindow(recordedAt, now, UsageLimitWindow)
}

// SessionUsageLimited reports whether sess carries an active non-AGY usage-limit cooldown.
func SessionUsageLimited(sess proto.Session, now time.Time) bool {
	if sess.Archived || sess.IsDeleted() || sess.Status == proto.StatusWorking {
		return false
	}
	if sess.TurnErrorKind != proto.TurnErrorUsageLimit {
		return false
	}
	// AGY uses independent per-model cooldowns; one exhausted AGY model must not
	// globally lock non-AGY or other-model directions.
	if sess.Agent == "agy" || proto.IsAgyAccountLauncher(sess.Launcher) {
		return false
	}
	reset := sess.TurnErrorResetsAt
	if reset == nil && sess.Work != nil && !sess.Work.ResetsAt.IsZero() {
		r := sess.Work.ResetsAt
		reset = &r
	}
	if reset != nil {
		if !reset.After(now) {
			return false
		}
		if reset.Sub(now) <= HealthLimitMax {
			return SessionModel(sess) == "" || !assistantwire.GatewayQuotaText(sess.TurnError)
		}
		return WithinRecentWindow(sess.UpdatedAt, now, UsageLimitWindow)
	}
	return WithinRecentWindow(sess.UpdatedAt, now, UsageLimitWindow)
}

// InQuietHours reports whether now falls inside the parsed quiet-hours window in loc.
func InQuietHours(rawQuietHours string, loc *time.Location, now time.Time) (string, bool) {
	if rawQuietHours == "" {
		return "", false
	}
	win, ok := settings.ParseQuietHours(rawQuietHours)
	if !ok {
		return "", false
	}
	if loc == nil {
		loc = time.UTC
	}
	return rawQuietHours, win.Contains(now.In(loc))
}

// EffectiveCap returns capLimit when positive, otherwise DefaultDirectionCap.
func EffectiveCap(capLimit int) int {
	if capLimit <= 0 {
		return DefaultDirectionCap
	}
	return capLimit
}

// BoundMachine returns the first non-empty trimmed machine ID in candidates that is not "auto".
func BoundMachine(candidates ...string) string {
	for _, raw := range candidates {
		m := strings.TrimSpace(raw)
		if m != "" && !strings.EqualFold(m, "auto") {
			return m
		}
	}
	return ""
}

// ReachableDevices indexes reachable devices with non-empty IDs by canonical ID.
func ReachableDevices(devices []assistantwire.Device, canonical func(string) string) map[string]assistantwire.Device {
	out := make(map[string]assistantwire.Device, len(devices))
	for _, d := range devices {
		if d.Reachable && d.ID != "" {
			key := d.ID
			if canonical != nil {
				key = canonical(d.ID)
			}
			out[key] = d
		}
	}
	return out
}

// HealthUsageLimited reports whether a launcher health record carries an active non-AGY usage limit.
func HealthUsageLimited(resetsAt *time.Time, limitResets map[string]time.Time, checkedAt, now time.Time) bool {
	if resetsAt != nil {
		if !resetsAt.After(now) {
			return false
		}
		if resetsAt.Sub(now) <= HealthLimitMax && (checkedAt.IsZero() || resetsAt.Sub(checkedAt) <= HealthLimitMax) {
			return true
		}
		return WithinRecentWindow(checkedAt, now, UsageLimitWindow)
	}
	if len(limitResets) > 0 {
		hasMisreadReset := false
		for _, t := range limitResets {
			if !t.After(now) {
				continue
			}
			if t.Sub(now) <= HealthLimitMax && (checkedAt.IsZero() || t.Sub(checkedAt) <= HealthLimitMax) {
				return true
			}
			hasMisreadReset = true
		}
		if hasMisreadReset {
			return WithinRecentWindow(checkedAt, now, UsageLimitWindow)
		}
		return false
	}
	return WithinRecentWindow(checkedAt, now, UsageLimitWindow)
}

// SessionInFlight reports whether sess holds an active execution slot.
func SessionInFlight(sess proto.Session) bool {
	if sess.Archived || sess.IsDeleted() {
		return false
	}
	return sess.Status == proto.StatusWorking ||
		sess.Starting ||
		sess.BackgroundWorking ||
		sess.BlockingBackgroundCount() > 0
}

// SessionIdle reports whether a leader session is cleanly idle and eligible for wake.
func SessionIdle(c proto.Session) bool {
	if !c.Assistant || c.Archived || c.IsDeleted() {
		return false
	}
	if c.Starting || c.BackgroundWorking || c.BlockingBackgroundCount() > 0 || c.PendingInteractions > 0 || c.AwaitsReply {
		return false
	}
	if c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.Status == proto.StatusOffline {
		return false
	}
	if c.State == proto.StateWorking || c.State == proto.StateNeedsYou {
		return false
	}
	return true
}

// StopBarsWake reports whether the way c stopped rules out starting it again for a wake: the stop causes a cold start
// for a message refuses (the user's stop or quit, a failed resume or compaction), or a turn Persona's own Stop
// interrupted. Those wait for a person.
func StopBarsWake(c proto.Session) bool {
	if c.TurnErrorKind == proto.TurnErrorStopped {
		return true
	}
	if c.Capabilities == nil {
		return false
	}
	switch c.Capabilities.StopCause {
	case proto.StopUser, proto.StopExit, proto.StopResumeFailed, proto.StopCompactFailed:
		return true
	}
	return false
}

// SessionWakeable reports whether a wake may be sent to a leader session: it is cleanly idle (SessionIdle), or it is
// resting, its process released after a quiet spell, with nothing queued or pending and no stop that waits for a person
// (StopBarsWake). A resting conversation resumes on its next message, so the wake is what brings it back.
func SessionWakeable(c proto.Session) bool {
	if SessionIdle(c) {
		return true
	}
	if !c.Assistant || c.Archived || c.IsDeleted() || c.Status != proto.StatusOffline {
		return false
	}
	if c.Starting || len(c.Queued) != 0 || c.BackgroundWorking || c.BlockingBackgroundCount() > 0 || c.PendingInteractions > 0 || c.AwaitsReply {
		return false
	}
	if c.State == proto.StateWorking || c.State == proto.StateNeedsYou {
		return false
	}
	return !StopBarsWake(c)
}

// LeaderSessionStatus classifies a leader session for autopull self-check before checking service-level relay or plan
// holds: a missing session or an offline session whose stop bars wake is leader_offline, pending user interactions are
// pending_decision, and an un-wakeable or non-ReportsTurnErrors session is leader_busy.
func LeaderSessionStatus(c proto.Session, ok bool) assistantwire.SelfCheckAutopullOutcome {
	if !ok || (c.Status == proto.StatusOffline && StopBarsWake(c)) {
		return assistantwire.SelfCheckAutopullLeaderOffline
	}
	if c.PendingInteractions > 0 || c.State == proto.StateNeedsYou {
		return assistantwire.SelfCheckAutopullPendingDecision
	}
	if !SessionWakeable(c) || !assistantwire.ReportsTurnErrors(c.Agent) {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	return ""
}

// BuildThroughputUsageBounds constructs strictly increasing microsecond-aligned span boundaries over
// [win7dStart, until] aligned to local clock hours and sub-hour night-window boundaries (startMin, endMin)
// in loc, explicitly split at win24hStart so every span has uniform day/night and 24h/7d membership.
func BuildThroughputUsageBounds(win7dStart, win24hStart, until time.Time, loc *time.Location, startMin, endMin int) []time.Time {
	if loc == nil {
		loc = time.UTC
	}
	win7dStart = win7dStart.UTC().Truncate(time.Microsecond)
	win24hStart = win24hStart.UTC().Truncate(time.Microsecond)
	until = until.UTC().Truncate(time.Microsecond)
	if !win7dStart.Before(until) {
		return nil
	}
	bounds := make([]time.Time, 0, 7*24+20)
	bounds = append(bounds, win7dStart)
	added24h := !win24hStart.After(win7dStart) || !win24hStart.Before(until)

	cur := win7dStart
	for cur.Before(until) {
		next := NextThroughputBoundary(cur, loc, startMin, endMin)
		if !next.After(cur) {
			next = cur.Add(time.Hour)
		}
		next = next.UTC().Truncate(time.Microsecond)
		if !next.After(cur) {
			next = cur.Add(time.Microsecond)
		}
		if !added24h && !win24hStart.After(next) {
			if win24hStart.After(cur) && win24hStart.Before(until) {
				bounds = append(bounds, win24hStart)
			}
			added24h = true
			if win24hStart.Equal(next) {
				cur = next
				continue
			}
		}
		if !next.Before(until) {
			break
		}
		bounds = append(bounds, next)
		cur = next
	}
	if !added24h && win24hStart.After(bounds[len(bounds)-1]) && win24hStart.Before(until) {
		bounds = append(bounds, win24hStart)
	}
	bounds = append(bounds, until)
	return bounds
}

// NextThroughputBoundary advances cur to the earliest local hour or sub-hour night-window boundary.
func NextThroughputBoundary(cur time.Time, loc *time.Location, startMin, endMin int) time.Time {
	next := NextLocalHourBoundary(cur, loc)
	local := cur.In(loc)
	curHour := local.Hour()
	curMin := local.Minute()
	for _, targetMin := range [2]int{startMin, endMin} {
		tm := targetMin % 60
		if tm == 0 || targetMin/60 != curHour || tm <= curMin {
			continue
		}
		cand := cur.Add(
			time.Duration(tm-curMin)*time.Minute -
				time.Duration(local.Second())*time.Second -
				time.Duration(local.Nanosecond()),
		).UTC().Truncate(time.Microsecond)
		if !cand.After(cur) || !cand.Before(next) {
			continue
		}
		cl := cand.In(loc)
		if cl.Hour()*60+cl.Minute() == targetMin {
			next = cand
		}
	}
	return next
}

// NextLocalHourBoundary advances cur to the next whole local clock hour in loc (handling sub-hour DST shifts).
func NextLocalHourBoundary(cur time.Time, loc *time.Location) time.Time {
	local := cur.In(loc)
	rem := time.Hour -
		time.Duration(local.Minute())*time.Minute -
		time.Duration(local.Second())*time.Second -
		time.Duration(local.Nanosecond())
	if rem <= 0 {
		rem = time.Hour
	}
	next := cur.Add(rem)
	nl := next.In(loc)
	if nl.Minute() != 0 || nl.Second() != 0 || nl.Nanosecond() != 0 {
		back := time.Duration(nl.Minute())*time.Minute +
			time.Duration(nl.Second())*time.Second +
			time.Duration(nl.Nanosecond())
		if cand := next.Add(-back); cand.After(cur) {
			next = cand
		}
	}
	return next
}

// RepositoryRows preserves stable task order and bounds the legacy fallback.
func RepositoryRows(ctx context.Context, todoIDs []string, batchStore interface {
	ListTodoRepositories(context.Context, []string) (map[string][]repository.TaskRepository, error)
}, repoStore interface {
	TodoRepositories(context.Context, string) (repository.TaskSet, error)
}) []repository.TaskRepository {
	var rows []repository.TaskRepository
	if len(todoIDs) > 0 {
		slices.Sort(todoIDs)
		if batchStore != nil {
			if byTodo, err := batchStore.ListTodoRepositories(ctx, todoIDs); err == nil {
				for _, id := range todoIDs {
					rows = append(rows, byTodo[id]...)
				}
			}
		} else if repoStore != nil {
			limit := min(len(todoIDs), 50)
			for _, id := range todoIDs[:limit] {
				if set, err := repoStore.TodoRepositories(ctx, id); err == nil {
					rows = append(rows, set.Repositories...)
				}
			}
		}
	}
	return rows
}
