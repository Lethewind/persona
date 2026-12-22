//! Unified Agent states, decoded as the iOS client and the hub do
//! (`spec/fixtures/sort/session_state.json`, `hub_state.json`).

use std::collections::{BTreeMap, HashMap};

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::agent_view_wire::{
    AgentPhase, AgentReason, AgentView, ReasonAsks, ReasonBackground, ReasonCards, ReasonHostUnknown,
    ReasonJustFinished, ReasonModel, ReasonNotRunning, ReasonRestartInterrupted, ReasonSeen, ReasonStartRefused,
    ReasonTerminalDialog, ReasonTurn, ReasonUnseen, ReasonUsageLimit,
};

/// A host fixture projection, kept here so ArkTS and JNI share the same decoding and validation rather than growing
/// separate state rules. It is not a production adapter, NAPI export or persisted client state.
#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct FixtureInput {
    pub kind: String,
    pub input: Value,
}

/// Project one session_state, hub_state or agent_view fixture into its complete JSON result.
pub fn project_fixture(input: &FixtureInput) -> Result<Value, String> {
    match input.kind.as_str() {
        "session_state" => {
            let sessions: Vec<ClientSession> = serde_json::from_value(input.input["sessions"].clone())
                .map_err(|_| "session_state: sessions does not decode".to_owned())?;
            let rows: Vec<_> = sessions.iter().map(session_state).collect();
            serde_json::to_value(serde_json::json!({"sessions": rows})).map_err(|e| e.to_string())
        }
        "hub_state" => {
            let session = input.input.get("session").ok_or("hub_state: session is missing")?;
            let status = session
                .get("status")
                .and_then(Value::as_str)
                .ok_or("hub_state: status is not a string")?;
            let pending_interactions = session
                .get("pending_interactions")
                .and_then(Value::as_i64)
                .ok_or("hub_state: pending_interactions is not an integer")?;
            let timestamp = |value: &Value| -> Result<Option<i128>, String> {
                if value.is_null() {
                    return Ok(None);
                }
                let text = value.as_str().ok_or("hub_state: timestamp is not a string or null")?;
                utc_timestamp(text)
                    .map(Some)
                    .ok_or("hub_state: invalid timestamp".into())
            };
            let updated_at = timestamp(session.get("updated_at").unwrap_or(&Value::Null))?;
            let seen_at = timestamp(input.input.get("seen_at").unwrap_or(&Value::Null))?;
            let state = AgentState::from_hub(&HubSession {
                status,
                pending_interactions,
                updated_at,
                seen_at,
            });
            Ok(serde_json::json!({"state": state.as_str()}))
        }
        "agent_view" => {
            let fleet: LegacyFleet = serde_json::from_value(input.input.clone())
                .map_err(|_| "agent_view: input does not decode".to_owned())?;
            serde_json::to_value(serde_json::json!({"views": legacy_views(&fleet)})).map_err(|e| e.to_string())
        }
        _ => Err("state: unknown projection kind".into()),
    }
}

/// A state known to every client. A future wire value decodes as `Unknown`.
#[derive(Clone, Copy, Debug, Default, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum AgentState {
    #[serde(rename = "needs_you")]
    NeedsYou,
    Working,
    Unread,
    Idle,
    Offline,
    #[default]
    Unknown,
}

impl AgentState {
    /// Client precedence: a present `state` wins, including an unknown value; null or absent falls back to `status`.
    /// The client never derives this from seen time or pending interactions.
    pub fn from_client(state: Option<&str>, status: Option<&str>) -> Self {
        match state {
            Some(value) => Self::parse(value),
            None => match status {
                Some("blocked") => Self::NeedsYou,
                Some("working") => Self::Working,
                Some("done") => Self::Unread,
                Some("idle") => Self::Idle,
                Some("offline") => Self::Offline,
                _ => Self::Unknown,
            },
        }
    }

    /// The hub maps host status, pending interactions and its separate seen record (`assistant/fleet.go: agentState`).
    pub fn from_hub(input: &HubSession<'_>) -> Self {
        if input.pending_interactions > 0 || input.status == "blocked" {
            return Self::NeedsYou;
        }
        match input.status {
            "working" => Self::Working,
            "done" => match (input.updated_at, input.seen_at) {
                (Some(updated), Some(seen)) if seen >= updated.saturating_sub(2_000_000_000) => Self::Idle,
                _ => Self::Unread,
            },
            "idle" => Self::Idle,
            "offline" => Self::Offline,
            _ => Self::Unknown,
        }
    }

    fn parse(value: &str) -> Self {
        match value {
            "needs_you" => Self::NeedsYou,
            "working" => Self::Working,
            "unread" => Self::Unread,
            "idle" => Self::Idle,
            "offline" => Self::Offline,
            _ => Self::Unknown,
        }
    }

    pub fn as_str(self) -> &'static str {
        match self {
            Self::NeedsYou => "needs_you",
            Self::Working => "working",
            Self::Unread => "unread",
            Self::Idle => "idle",
            Self::Offline => "offline",
            Self::Unknown => "unknown",
        }
    }

    pub fn is_live(self) -> bool {
        self != Self::Offline
    }

    pub fn is_quiet(self) -> bool {
        matches!(self, Self::Idle | Self::Unknown)
    }
}

/// The parts of an iOS session used by the unified-state projection. Dates stay in their wire form.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq)]
pub struct ClientSession {
    #[serde(default)]
    pub machine_id: String,
    pub session_id: String,
    #[serde(default)]
    pub state: Option<String>,
    #[serde(default)]
    pub status: Option<String>,
    #[serde(default)]
    pub state_since: Option<String>,
    #[serde(default)]
    pub updated_at: Option<String>,
    #[serde(default)]
    pub waiting: Option<bool>,
    #[serde(default)]
    pub background: Option<Vec<serde_json::Value>>,
    #[serde(rename = "loop", default)]
    pub loop_info: Option<serde_json::Value>,
    #[serde(default)]
    pub subagents: Option<Vec<Subagent>>,
    #[serde(default)]
    pub workflows: Option<Vec<WorkflowRun>>,
    #[serde(default)]
    pub work: Option<WorkState>,
    #[serde(default)]
    pub workflow_progress: Option<WorkflowRun>,
    #[serde(default)]
    pub app_hub_group: Option<String>,
}

/// Only running children make a quiet session waiting.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq)]
pub struct Subagent {
    pub running: bool,
}

/// A workflow's explicit running flag wins; an older hub's status is the fallback.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq)]
pub struct WorkflowRun {
    #[serde(default)]
    pub task_id: Option<String>,
    #[serde(default)]
    pub run_id: Option<String>,
    #[serde(default)]
    pub running: Option<bool>,
    #[serde(default)]
    pub status: Option<String>,
}

impl WorkflowRun {
    fn is_running(&self) -> bool {
        if self.task_id.is_none() && self.run_id.is_none() {
            return false;
        }
        self.running.unwrap_or(self.status.as_deref() == Some("running"))
    }
}

/// The hub's triage fields that say it will wake a quiet session.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq)]
pub struct WorkState {
    pub phase: String,
    /// Current work summary searched by iOS's conversation, assistant and errors scopes.
    #[serde(default)]
    pub line: Option<String>,
    #[serde(default)]
    pub on: Option<String>,
    #[serde(default)]
    pub wait: Option<String>,
    #[serde(default)]
    pub wake_at: Option<String>,
    #[serde(default)]
    pub agent: Option<serde_json::Value>,
}

impl WorkState {
    fn hub_waits(&self) -> bool {
        if self.phase != "blocked" || self.on.as_deref() == Some("user") {
            return false;
        }
        self.wake_at.is_some()
            || (self.on.as_deref() == Some("external")
                && self.wait.as_deref().unwrap_or("").is_empty()
                && self.agent.is_none())
    }
}

/// The row's id, decoded state and the fields the Agents list derives from them.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct SessionState {
    pub id: String,
    pub state: AgentState,
    pub is_live: bool,
    pub is_quiet: bool,
    pub is_waiting: bool,
    /// `None` represents the client's distant-past sort date.
    pub sort_date: Option<String>,
}

/// Decode a client session. A summary row's `waiting` replaces the detailed waiting derivation, as on iOS.
pub fn session_state(session: &ClientSession) -> SessionState {
    let state = AgentState::from_client(session.state.as_deref(), session.status.as_deref());
    let group = session.app_hub_group.as_deref().unwrap_or("");
    let prefix = if group.is_empty() {
        String::new()
    } else {
        format!("{group}|")
    };
    let detailed_waiting = session.loop_info.is_some()
        || session.background.as_ref().is_some_and(|tasks| !tasks.is_empty())
        || session
            .subagents
            .as_ref()
            .is_some_and(|agents| agents.iter().any(|agent| agent.running))
        || session.work.as_ref().is_some_and(WorkState::hub_waits)
        || running_workflows(session);
    let is_quiet = state.is_quiet();
    SessionState {
        id: format!("{prefix}{}/{}", session.machine_id, session.session_id),
        state,
        is_live: state.is_live(),
        is_quiet,
        is_waiting: is_quiet && session.waiting.unwrap_or(detailed_waiting),
        sort_date: if state == AgentState::Working {
            session.state_since.clone().or_else(|| session.updated_at.clone())
        } else {
            session.updated_at.clone()
        },
    }
}

fn running_workflows(session: &ClientSession) -> bool {
    if session.waiting.is_some() {
        return session.workflow_progress.as_ref().is_some_and(WorkflowRun::is_running);
    }
    session
        .workflows
        .as_ref()
        .is_some_and(|runs| runs.iter().any(WorkflowRun::is_running))
}

/// The hub-side session fields that participate in its unified state. Timestamps are nanoseconds from the Unix epoch.
pub struct HubSession<'a> {
    pub status: &'a str,
    pub pending_interactions: i64,
    pub updated_at: Option<i128>,
    pub seen_at: Option<i128>,
}

/// Parse the UTC RFC 3339 shape the hub emits. This is a calendar calculation, not a clock: no current time is read.
/// The fractional part is truncated to nanoseconds. Offsets and impossible calendar fields are rejected.
pub fn utc_timestamp(value: &str) -> Option<i128> {
    let b = value.as_bytes();
    if b.len() < 20 || b.last() != Some(&b'Z') {
        return None;
    }
    let number = |start: usize, len: usize| -> Option<i128> {
        let bytes = b.get(start..start + len)?;
        if !bytes.iter().all(u8::is_ascii_digit) {
            return None;
        }
        Some(bytes.iter().fold(0_i128, |n, digit| n * 10 + i128::from(digit - b'0')))
    };
    if b.get(4) != Some(&b'-')
        || b.get(7) != Some(&b'-')
        || b.get(10) != Some(&b'T')
        || b.get(13) != Some(&b':')
        || b.get(16) != Some(&b':')
    {
        return None;
    }
    let year = number(0, 4)?;
    let month = number(5, 2)?;
    let day = number(8, 2)?;
    let hour = number(11, 2)?;
    let minute = number(14, 2)?;
    let second = number(17, 2)?;
    if !(1..=12).contains(&month)
        || day < 1
        || day > i128::from(days_in_month(year, month))
        || hour >= 24
        || minute >= 60
        || second >= 60
    {
        return None;
    }
    let fraction = if b.get(19) == Some(&b'.') {
        let digits = &b[20..b.len() - 1];
        if digits.is_empty() || !digits.iter().all(u8::is_ascii_digit) {
            return None;
        }
        digits
            .iter()
            .take(9)
            .fold(0_i128, |n, digit| n * 10 + i128::from(digit - b'0'))
            * 10_i128.pow(9_u32.saturating_sub(u32::try_from(digits.len().min(9)).ok()?))
    } else {
        if b.len() != 20 {
            return None;
        }
        0
    };
    Some(
        ((days_from_civil(year, month, day) * 86_400 + hour * 3_600 + minute * 60 + second) * 1_000_000_000) + fraction,
    )
}

fn days_in_month(year: i128, month: i128) -> u8 {
    match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        4 | 6 | 9 | 11 => 30,
        2 if year % 4 == 0 && (year % 100 != 0 || year % 400 == 0) => 29,
        2 => 28,
        _ => 0,
    }
}

// Howard Hinnant's proleptic-Gregorian days_from_civil, with 1970-01-01 as day zero.
fn days_from_civil(year: i128, month: i128, day: i128) -> i128 {
    let year = year - i128::from(month <= 2);
    let era = year.div_euclid(400);
    let year_of_era = year - era * 400;
    let shifted_month = month + if month > 2 { -3 } else { 9 };
    let day_of_year = (153 * shifted_month + 2) / 5 + day - 1;
    let day_of_era = year_of_era * 365 + year_of_era / 4 - year_of_era / 100 + day_of_year;
    era * 146_097 + day_of_era - 719_468
}

// ---------------------------------------------------------------------------------------------------------------------
// The old-hub AgentView fallback (#15397, P5d).
//
// A manager that predates `Session.view` sends only the frozen `state` / `status` and the decorated flags. This is the one
// place a client infers the five-phase view from them (`docs/protocol/agent-states.md`, "Five phases"); keep its
// precedence in step with the manager's `assistant/agentview.Decide` and `fleetcountadapt.Views`. Every case of
// `spec/fixtures/agent-view` replays through `legacy_views`.

/// What a session may still do, as far as Continue goes.
#[derive(Clone, Debug, Default, Deserialize, Eq, PartialEq)]
pub struct Capabilities {
    #[serde(default)]
    pub send: bool,
    #[serde(default)]
    pub terminal: bool,
}

/// The triage field the fallback reads.
#[derive(Clone, Debug, Default, Deserialize, Eq, PartialEq)]
pub struct LegacyWork {
    #[serde(default)]
    pub just_finished: bool,
}

/// The fields of a session from an older manager that decide its view. `view`, when present, is the manager's own and
/// always wins.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
pub struct LegacySession {
    #[serde(default)]
    pub machine_id: String,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub view: Option<AgentView>,
    #[serde(default)]
    pub state: Option<String>,
    #[serde(default)]
    pub status: Option<String>,
    #[serde(default)]
    pub pending_interactions: Option<i64>,
    #[serde(default)]
    pub background_working: bool,
    #[serde(default)]
    pub background_waiting: bool,
    #[serde(default)]
    pub capabilities: Option<Capabilities>,
    #[serde(default)]
    pub start_error: Option<String>,
    #[serde(default)]
    pub start_error_code: Option<String>,
    #[serde(default)]
    pub start_error_args: Option<BTreeMap<String, String>>,
    #[serde(default)]
    pub turn_error: Option<String>,
    #[serde(default)]
    pub turn_error_kind: Option<String>,
    #[serde(default)]
    pub turn_error_code: Option<String>,
    #[serde(default)]
    pub turn_error_resets_at: Option<String>,
    #[serde(default)]
    pub turn_error_resumes: bool,
    #[serde(default)]
    pub awaits_reply: bool,
    #[serde(default)]
    pub asks: Option<String>,
    #[serde(default)]
    pub work: Option<LegacyWork>,
    #[serde(default)]
    pub assistant: bool,
    #[serde(default)]
    pub hidden_by_directory: bool,
    #[serde(default)]
    pub folded_under: Option<String>,
    #[serde(default)]
    pub folded_under_machine_id: Option<String>,
    #[serde(default)]
    pub space_name: Option<String>,
    /// The owner keeps this session's task quiet: listed, never counted.
    #[serde(default)]
    pub quiet: bool,
}

/// A pending card, as far as the fallback reads it.
#[derive(Clone, Debug, Default, Deserialize, Eq, PartialEq)]
pub struct LegacyCard {
    /// The hub group and manager owning the card, when a client lists several (the sort's input); absent in one
    /// manager's snapshot.
    #[serde(default)]
    pub app_hub_group: Option<String>,
    #[serde(default)]
    pub manager: Option<String>,
    #[serde(default)]
    pub machine_id: String,
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub kind: String,
    /// The card's task's supervisor answers it first.
    #[serde(default)]
    pub delegating: bool,
}

/// The owner's mute switches, keyed `machine/session` and `machine/space`.
#[derive(Clone, Debug, Default, Deserialize, Eq, PartialEq)]
pub struct LegacyMutes {
    #[serde(default)]
    pub sessions: Vec<String>,
    #[serde(default)]
    pub spaces: Vec<String>,
    #[serde(default)]
    pub allowed: Vec<String>,
}

impl LegacyMutes {
    /// A session's own switch sits on top of its space's.
    pub fn mutes(&self, session: &LegacySession) -> bool {
        let key = session.key();
        if self.sessions.contains(&key) {
            return true;
        }
        if self.allowed.contains(&key) {
            return false;
        }
        session
            .space_name
            .as_deref()
            .is_some_and(|space| !space.is_empty() && self.spaces.contains(&format!("{}/{space}", session.machine_id)))
    }
}

/// One manager's snapshot: its sessions, its pending cards, the owner's mutes and the quiet sessions' keys. This is
/// `spec/fixtures/agent-view`'s input shape.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
pub struct LegacyFleet {
    #[serde(default)]
    pub sessions: Vec<LegacySession>,
    #[serde(default)]
    pub interactions: Vec<LegacyCard>,
    #[serde(default)]
    pub mutes: LegacyMutes,
    #[serde(default)]
    pub quiet: Vec<String>,
    /// The cards are not known yet (the client has not read them): read each session alone, by its own
    /// `pending_interactions`, as `infer_view` does.
    #[serde(default)]
    pub alone: bool,
}

/// One session's view, keyed `machine/session`.
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct KeyedView {
    pub id: String,
    pub view: AgentView,
}

fn text(value: &Option<String>) -> Option<&str> {
    value.as_deref().filter(|text| !text.is_empty())
}

impl LegacySession {
    pub fn key(&self) -> String {
        format!("{}/{}", self.machine_id, self.session_id)
    }

    /// The oldest hubs sent only status (`spec/fixtures/sort/session_state.json`). A present state, including a future
    /// value, takes precedence over that translation.
    fn host_state(&self) -> &str {
        if let Some(state) = self.state.as_deref() {
            return state;
        }
        match self.status.as_deref() {
            Some("blocked") => "needs_you",
            Some("done") => "unread",
            Some(status @ ("working" | "idle" | "offline")) => status,
            _ => "unknown",
        }
    }

    fn listed(&self) -> bool {
        !self.assistant && !self.hidden_by_directory
    }

    /// The parent this session folds under on its own computer.
    fn local_parent(&self) -> Option<&str> {
        if self
            .folded_under_machine_id
            .as_deref()
            .is_some_and(|machine| !machine.is_empty() && machine != self.machine_id)
        {
            return None;
        }
        self.folded_under
            .as_deref()
            .filter(|parent| !parent.is_empty() && *parent != self.session_id)
    }
}

fn view(phase: AgentPhase, reason: AgentReason, rank: i64) -> AgentView {
    AgentView {
        phase,
        reason: Some(reason),
        counted: None,
        rank,
    }
}

fn waiting(cards: i64, counted: bool, held: bool) -> AgentView {
    let reason = if cards > 0 {
        AgentReason::Cards(ReasonCards {
            n: cards,
            held: held.then_some(true),
        })
    } else {
        AgentReason::TerminalDialog(ReasonTerminalDialog {})
    };
    AgentView {
        phase: AgentPhase::NeedsYou,
        reason: Some(reason),
        counted: counted.then_some(true),
        rank: if counted { 10 } else { 11 },
    }
}

/// A session's view from its own turn, when no card or dialog row decides it.
fn turn_view(session: &LegacySession, state: &str) -> AgentView {
    if state == "needs_you" {
        return waiting(0, false, false);
    }
    if state == "working" {
        if !session.background_working {
            return view(AgentPhase::Working, AgentReason::Turn(ReasonTurn {}), 30);
        }
        let waits = session.background_waiting;
        let reason = AgentReason::Background(ReasonBackground {
            waiting: waits.then_some(true),
        });
        return view(AgentPhase::Working, reason, if waits { 32 } else { 31 });
    }
    if !matches!(state, "idle" | "unread") && session.status.as_deref() == Some("interrupted") {
        let resumable = session
            .capabilities
            .as_ref()
            .is_none_or(|capabilities| capabilities.send || capabilities.terminal);
        let reason = AgentReason::RestartInterrupted(ReasonRestartInterrupted {
            resumable: resumable.then_some(true),
        });
        return view(AgentPhase::Error, reason, 0);
    }
    if text(&session.start_error).is_some() || text(&session.start_error_code).is_some() {
        let reason = AgentReason::StartRefused(ReasonStartRefused {
            code: text(&session.start_error_code).map(str::to_owned),
            args: session.start_error_args.clone().filter(|args| !args.is_empty()),
        });
        return view(AgentPhase::Error, reason, 0);
    }
    if text(&session.turn_error).is_some() && session.turn_error_kind.as_deref() != Some("stopped") {
        if session.turn_error_kind.as_deref() == Some("usage_limit") {
            let resumes = session.turn_error_resumes;
            let reason = AgentReason::UsageLimit(ReasonUsageLimit {
                resets_at: text(&session.turn_error_resets_at).map(str::to_owned),
                resumes: resumes.then_some(true),
            });
            return view(AgentPhase::Error, reason, if resumes { 1 } else { 0 });
        }
        let reason = AgentReason::Model(ReasonModel {
            code: text(&session.turn_error_code).map(str::to_owned),
        });
        return view(AgentPhase::Error, reason, 0);
    }
    if matches!(state, "unread" | "idle") && session.awaits_reply {
        let unseen = state == "unread";
        let reason = AgentReason::Asks(ReasonAsks {
            question: session
                .asks
                .as_deref()
                .map(str::trim)
                .filter(|question| !question.is_empty())
                .map(str::to_owned),
            unseen: unseen.then_some(true),
        });
        return view(AgentPhase::Done, reason, if unseen { 20 } else { 21 });
    }
    match state {
        "unread" => view(AgentPhase::Done, AgentReason::Unseen(ReasonUnseen {}), 20),
        "idle" if session.work.as_ref().is_some_and(|work| work.just_finished) => {
            view(AgentPhase::Done, AgentReason::JustFinished(ReasonJustFinished {}), 22)
        }
        "idle" => view(AgentPhase::Idle, AgentReason::Seen(ReasonSeen {}), 40),
        "offline" => view(AgentPhase::Idle, AgentReason::NotRunning(ReasonNotRunning {}), 42),
        _ => view(AgentPhase::Idle, AgentReason::HostUnknown(ReasonHostUnknown {}), 41),
    }
}

/// Infer one session's view from the session alone, as a list without its manager's cards must. A session carrying
/// the manager's `view` keeps it. Use `legacy_views` for exact counts, card ownership, folded rows and mute ranks.
pub fn infer_view(session: &LegacySession) -> AgentView {
    if let Some(view) = &session.view {
        return view.clone();
    }
    let state = session.host_state();
    let cards = session.pending_interactions.unwrap_or(0);
    if cards > 0 || state == "needs_you" {
        return waiting(
            cards,
            session.listed() && !session.quiet && session.local_parent().is_none(),
            false,
        );
    }
    turn_view(session, state)
}

#[derive(Default)]
struct OwnCards {
    total: i64,
    supervised: i64,
    has_owner_card: bool,
}

#[derive(Default)]
struct FleetRow {
    cards: i64,
    has_owner_card: bool,
    has_dialog: bool,
}

/// Every session's view in one manager's snapshot, in the order of `fleet.sessions` (a repeated key keeps its first
/// place and its last session, as the manager's map does). A session carrying the manager's `view` keeps it; the
/// others are inferred with that snapshot's cards, folds, mutes and quiet sessions. The manager decides each computer
/// on its own: a missing, hidden or cross-computer parent leaves the child its own row.
pub fn legacy_views(fleet: &LegacyFleet) -> Vec<KeyedView> {
    let sessions: Vec<LegacySession> = fleet
        .sessions
        .iter()
        .map(|session| {
            let mut session = session.clone();
            session.quiet |= fleet.quiet.contains(&session.key());
            session
        })
        .collect();
    if fleet.alone {
        return sessions
            .iter()
            .filter(|session| !session.machine_id.trim().is_empty() && !session.session_id.trim().is_empty())
            .map(|session| {
                let mut view = infer_view(session);
                if session.view.is_none()
                    && fleet.mutes.mutes(session)
                    && !matches!(view.phase, AgentPhase::NeedsYou | AgentPhase::Idle)
                {
                    view.rank = view.rank / 10 * 10 + 9;
                }
                KeyedView {
                    id: session.key(),
                    view,
                }
            })
            .collect();
    }
    legacy_views_with(&sessions, &fleet.interactions, |index| {
        fleet.mutes.mutes(&sessions[index])
    })
}

/// `legacy_views` with the caller's own mute rule, given each session's index in `sessions`; a session's `quiet` is
/// read as it is.
pub fn legacy_views_with(
    sessions: &[LegacySession],
    interactions: &[LegacyCard],
    muted: impl Fn(usize) -> bool,
) -> Vec<KeyedView> {
    let mut order: Vec<String> = Vec::new();
    let mut by_key: HashMap<String, (usize, &LegacySession)> = HashMap::new();
    for (index, session) in sessions.iter().enumerate() {
        if session.machine_id.trim().is_empty() || session.session_id.trim().is_empty() {
            continue;
        }
        let key = session.key();
        if by_key.insert(key.clone(), (index, session)).is_none() {
            order.push(key);
        }
    }

    let mut own_cards: HashMap<&str, OwnCards> = HashMap::new();
    for card in interactions {
        let key = format!("{}/{}", card.machine_id, card.session_id);
        let Some((asker, _)) = by_key.get_key_value(&key) else {
            continue;
        };
        if card.id.trim().is_empty() {
            continue;
        }
        let own = own_cards.entry(asker.as_str()).or_default();
        own.total += 1;
        if !card.delegating {
            own.has_owner_card = true;
        } else if card.kind != "question" {
            own.supervised += 1;
        }
    }

    // Where a session's card or dialog row is listed: under its furthest listed local parent.
    let row_host = |key: &str| -> String {
        let mut host = key.to_owned();
        for _ in 0..by_key.len() {
            let session = by_key[&host].1;
            let Some(under) = session.local_parent() else {
                break;
            };
            let parent = format!("{}/{under}", session.machine_id);
            match by_key.get(&parent) {
                Some((_, parent_session)) if parent_session.listed() => host = parent,
                _ => break,
            }
        }
        host
    };

    let mut rows: HashMap<String, FleetRow> = HashMap::new();
    for key in &order {
        let session = by_key[key].1;
        if !session.listed() {
            continue;
        }
        let own = own_cards.get(key.as_str());
        let cards = own.map_or(0, |own| own.total - own.supervised);
        let dialog = own.is_none() && session.host_state() == "needs_you";
        if cards == 0 && !dialog {
            continue;
        }
        let row = rows.entry(row_host(key)).or_default();
        row.cards += cards;
        row.has_owner_card |= own.is_some_and(|own| own.has_owner_card);
        row.has_dialog |= dialog;
    }

    order
        .iter()
        .map(|key| {
            let (index, session) = by_key[key];
            if let Some(view) = &session.view {
                return KeyedView {
                    id: key.clone(),
                    view: view.clone(),
                };
            }
            let muted = muted(index);
            let own = own_cards.get(key.as_str());
            let mut view = if let Some(row) = rows.get(key) {
                waiting(
                    row.cards,
                    !muted && !session.quiet && (row.has_owner_card || row.has_dialog),
                    !row.has_owner_card,
                )
            } else if let Some(own) = own {
                if own.total == own.supervised {
                    self::view(AgentPhase::Working, AgentReason::Turn(ReasonTurn {}), 30)
                } else {
                    waiting(own.total, false, !own.has_owner_card)
                }
            } else {
                turn_view(session, session.host_state())
            };
            if muted && !matches!(view.phase, AgentPhase::NeedsYou | AgentPhase::Idle) {
                view.rank = view.rank / 10 * 10 + 9;
            }
            KeyedView { id: key.clone(), view }
        })
        .collect()
}
