"""The traelite connector: status, read-only tools, confirmed actions, Inbox, threads and sign-in.

Hub calls read the local database; network reads belong to the scheduler's thread and to login.step.  The three
write actions and channel replies use one POST per persisted request/ref key and never retry an ambiguous result.
"""
import base64
import hashlib
import json
import threading
from urllib.parse import quote

from . import attachments
from . import normalizer as norm
from . import passport_login, redact
from .actions import INTERRUPT_TOOL, ActionService
from .channel import DEFAULT_PREFIX, DEFAULT_SUFFIX, ChannelService, normalize_prefix, normalize_suffix
from .frontier import FrontierManager
from .scheduler import EVERY, Scheduler, Syncer, account_uid_hash, now_ms
from .threads import group_thread, parse_group_thread
from .trae_http import Client, UpstreamError, parse_cookie
from .wire import RpcError
from .write_client import install_card_observer
from .write_store import WriteStore

ID = "traelite"
SECRETS = "connector.secrets."
SCHEMA_VERSION = 1
SECRET_VERSION = 2
PENDING_LOGIN_MS = 5 * 60 * 1000
DONE_KEPT_MS = 24 * 3600 * 1000
INBOX_WINDOW_MS = 7 * 24 * 3600 * 1000
ARCHIVE_DEFAULT, ARCHIVE_MOST = 200, 500
THREAD_DEFAULT, THREAD_MOST = 20, 50
CONTEXT_LINES = 10

CONFIG_DEFAULTS = {"base_url": "", "project_group_ids": [], "group_scope": "projects", "inbox_mode": "projects",
                   "history_backfill_days": 30, "message_retention_days": 30, "triage_rules": "", "workspace_id": "",
                   "organization_id": "", "enterprise_id": "", "login_method": "auto", "realtime_enabled": True,
                   "deeplink_mode": "conversation", "deeplink_message_template": "", "deeplink_card_template": "",
                   "agent_trigger_prefix": DEFAULT_PREFIX, "agent_reply_suffix": DEFAULT_SUFFIX}


def parse_config(raw):
    """The extension's configuration with defaults, bounds and ids checked; never raises (the status says what is
    wrong instead)."""
    raw = raw if isinstance(raw, dict) else {}
    c = dict(CONFIG_DEFAULTS)
    c["base_url"] = raw.get("base_url") if isinstance(raw.get("base_url"), str) else ""
    ids = raw.get("project_group_ids") if isinstance(raw.get("project_group_ids"), list) else []
    c["project_group_ids"] = sorted({norm.sid(x) for x in ids[:50]} - {""})
    if raw.get("group_scope") in ("projects", "all"):
        c["group_scope"] = raw["group_scope"]
    if raw.get("inbox_mode") in ("mentions", "projects", "all"):
        c["inbox_mode"] = raw["inbox_mode"]
    for key, lo, hi in (("history_backfill_days", 1, 90), ("message_retention_days", 1, 365)):
        v = raw.get(key)
        if isinstance(v, int) and not isinstance(v, bool) and lo <= v <= hi:
            c[key] = v
    c["triage_rules"] = (raw.get("triage_rules") or "")[:4000] if isinstance(raw.get("triage_rules"), str) else ""
    c["workspace_id"] = norm.sid(raw.get("workspace_id"))
    org = raw.get("organization_id") if isinstance(raw.get("organization_id"), str) else ""
    c["organization_id"] = "" if org.strip() == norm.PERSONAL_ACCOUNT else norm.sid(org)
    ent = raw.get("enterprise_id") if isinstance(raw.get("enterprise_id"), str) else ""
    c["enterprise_id"] = ent.strip() if norm.ID_RE.match(ent.strip() or "-") else ""
    if raw.get("login_method") in ("auto", "qr", "cookie"):
        c["login_method"] = raw["login_method"]
    if isinstance(raw.get("realtime_enabled"), bool):
        c["realtime_enabled"] = raw["realtime_enabled"]
    if raw.get("deeplink_mode") in norm.DEEPLINK_LEVELS:
        c["deeplink_mode"] = raw["deeplink_mode"]
    for key in ("deeplink_message_template", "deeplink_card_template"):
        value = raw.get(key)
        if isinstance(value, str):
            c[key] = value[:2000]
    c["agent_trigger_prefix"] = normalize_prefix(raw.get("agent_trigger_prefix"))
    c["agent_reply_suffix"] = normalize_suffix(raw.get("agent_reply_suffix"))
    return c


def acct_hash(account_id):
    return hashlib.sha256(account_id.encode()).hexdigest()[:16]


def q(s):
    return quote(s, safe="")


def unq(s):
    from urllib.parse import unquote
    return unquote(s)


# tool schemas (Route B appendix B), checked again on every call

def _obj(props, required=()):
    s = {"type": "object", "additionalProperties": False, "properties": props}
    if required:
        s["required"] = list(required)
    return s


AGENT_STATES = ["all", "starting", "running", "waiting_confirmation", "blocked", "idle", "completed", "failed",
                "offline", "unknown"]
TOOLS = [
    {"name": "traelite_status",
     "description": "查看 TRAE Lite 登录、同步新鲜度、熔断原因、缓存数量和历史回扫进度。不访问上游。",
     "input_schema": _obj({})},
    {"name": "traelite_groups",
     "description": "列出已发现的 TRAE 会话（置顶项目群、Agent 1v1 与项目群），置顶优先，其次按最后活跃时间倒序；返回稳定群 ID、未读、待确认标记、回扫水位和直达链接。",
     "input_schema": _obj({
         "query": {"type": "string", "maxLength": 100, "description": "按群标题或工作空间名做大小写不敏感的包含匹配。"},
         "pinned_only": {"type": "boolean", "default": False},
         "project_only": {"type": "boolean", "default": False, "description": "只返回 project_group_ids 中的群。"},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50, "default": 20},
         "cursor": {"type": "string", "maxLength": 512, "description": "上一页返回的 next_cursor；第一页留空或省略。"}})},
    {"name": "traelite_messages",
     "description": "读取一个已同步 TRAE 会话的可读消息（已滤掉思考与工具调用过程），按时间最旧在前；可用 before 向前翻页。只返回本地缓存，不触发审批或回复。",
     "input_schema": _obj({
         "group_id": {"type": "string", "minLength": 1, "maxLength": 128},
         "topic_id": {"type": "string", "maxLength": 128, "description": "子会话 ID；省略时返回整个会话。"},
         "before": {"type": "string", "maxLength": 512, "description": "上一页返回的 before；第一页留空或省略。"},
         "limit": {"type": "integer", "minimum": 1, "maximum": 50, "default": 20}}, ["group_id"])},
    {"name": "traelite_get_attachment",
     "description": "按消息附件的稳定 ref 按需下载一个附件（只接受 ref，不接受 URL 或 file_uri），返回缓存路径、"
                    "元数据和文本摘录；不自动下载，不执行附件内容。图片不超过 1 MiB 时随工具返回。",
     "input_schema": _obj({
         "ref": {"type": "string", "minLength": 3, "maxLength": 300,
                 "description": "消息附件返回的 m:<message_id>:<key> 引用。"},
         "want_text": {"type": "boolean", "default": True,
                       "description": "文本类附件是否返回最多 20000 字摘录；默认 true。"}}, ["ref"])},
    {"name": "traelite_agents",
     "description": "列出 TRAE Agent 的运行状态、所在项目、最后活跃时间、阻塞原因和待确认请求。",
     "input_schema": _obj({
         "state": {"type": "string", "enum": AGENT_STATES, "default": "all"},
         "project_id": {"type": "string", "maxLength": 128},
         "limit": {"type": "integer", "minimum": 1, "maximum": 100, "default": 30},
         "cursor": {"type": "string", "maxLength": 512}})},
    {"name": "traelite_pending",
     "description": "只列当前等待本人确认的 TRAE Agent 请求，按请求时间从早到晚排序，并给出在 TRAE 中处理的会话级直达链接。"
                    "能否提交及选项见 traelite_interrupt_card；实际提交走每次手机确认的 traelite_respond_interrupt。",
     "input_schema": _obj({
         "project_id": {"type": "string", "maxLength": 128},
         "limit": {"type": "integer", "minimum": 1, "maximum": 100, "default": 50},
         "cursor": {"type": "string", "maxLength": 512}})},
    INTERRUPT_TOOL,
]
# What the tools enforce (above) and what tools.list advertises: the hub holds tools.list to snake_case keys, so the
# advertised schemas leave out additionalProperties, minLength and maxLength; check_args still enforces all three.
_TOOL_SCHEMAS = {t["name"]: t["input_schema"] for t in TOOLS}


def _advertised(schema):
    if isinstance(schema, dict):
        return {k: _advertised(v) for k, v in schema.items() if k == k.lower() or k == "properties"}
    if isinstance(schema, list):
        return [_advertised(v) for v in schema]
    return schema


def _with_limits(name, spec):
    """A string property's length limit, said in its description since the advertised schema cannot carry it."""
    if spec.get("type") == "string" and "maxLength" in spec:
        spec = dict(spec)
        spec["description"] = (spec.get("description", "") + "（最长 %d 个字符）" % spec["maxLength"]).strip()
    return spec


ADVERTISED = [{"name": t["name"], "description": t["description"] + " 未知参数会被拒绝。",
               "input_schema": _advertised(dict(t["input_schema"], properties={
                   k: _with_limits(k, v) for k, v in t["input_schema"]["properties"].items()}))} for t in TOOLS]


def check_args(name, args):
    """args held to the tool's schema: an object, no unknown field, types, lengths, bounds, enums."""
    schema = _TOOL_SCHEMAS[name]
    if args is None:
        args = {}
    if not isinstance(args, dict):
        raise RpcError("参数必须是对象", "invalid_params")
    for k in args:
        if k not in schema["properties"]:
            raise RpcError("未知参数 %s" % redact.text(k, 40), "invalid_params")
    for k in schema.get("required", []):
        if k not in args:
            raise RpcError("缺少参数 %s" % k, "invalid_params")
    out = {}
    for k, spec in schema["properties"].items():
        if k not in args:
            if "default" in spec:
                out[k] = spec["default"]
            continue
        v = args[k]
        t = spec["type"]
        if t == "string":
            if not isinstance(v, str) or len(v) > spec.get("maxLength", 1 << 30) or len(v) < spec.get("minLength", 0):
                raise RpcError("参数 %s 不是合规字符串" % k, "invalid_params")
            if "enum" in spec and v not in spec["enum"]:
                raise RpcError("参数 %s 取值不在允许范围" % k, "invalid_params")
        elif t == "integer":
            if not isinstance(v, int) or isinstance(v, bool) or not spec["minimum"] <= v <= spec["maximum"]:
                raise RpcError("参数 %s 应为 %d~%d 的整数" % (k, spec["minimum"], spec["maximum"]), "invalid_params")
        elif t == "boolean":
            if not isinstance(v, bool):
                raise RpcError("参数 %s 应为布尔值" % k, "invalid_params")
        out[k] = v
    return out


def _offset(cursor):
    if not cursor:
        return 0
    if not cursor.startswith("o:") or not cursor[2:].isdigit() or len(cursor) > 12:
        raise RpcError("cursor 无效", "invalid_params")
    return int(cursor[2:])


def _before(key):
    """A thread/messages page key: v1:<sent_at_ms>:<seq>."""
    if not key:
        return None
    parts = key.split(":")
    if len(parts) != 3 or parts[0] != "v1" or not parts[1].isdigit() or not parts[2].isdigit():
        raise RpcError("before 无效", "invalid_params")
    return int(parts[1]), int(parts[2])


class Connector:
    def __init__(self, store, hub, config, make_client=Client, clock=now_ms, frontier_url="", frontier_settings=None,
                 hint_interval_ms=8000, pending_recheck_ms=8000, media_origins=()):
        self.store = store
        self.hub = hub
        self.config = parse_config(config)
        self.make_client = make_client
        self.clock = clock
        self.frontier_url = frontier_url
        self.frontier_settings = frontier_settings
        self._hint_interval_ms = hint_interval_ms
        self._pending_recheck_ms = pending_recheck_ms
        self.attachments = attachments.Manager(
            store, lambda: self.syncer.client if self.syncer else None, lambda: self.account, clock,
            explicit_origins=media_origins)
        self._lock = threading.RLock()
        self._login_lock = threading.RLock()
        self._secret_lock = threading.RLock()
        self._running = False
        self.config_error = ""
        try:
            self.origin = norm.origin(self.config["base_url"])
        except norm.BadBaseURL as e:
            self.origin, self.config_error = "", str(e)
        self.session = None  # v2 secret dict: cookie/account_id/account_name/login_method/saved_at, memory only
        self.syncer = None
        self.frontier = None
        self._qr = None
        self._pending_login = None
        self.loaded = threading.Event()
        self.ever_ok = False
        self.last_error = None
        self.scheduler = Scheduler(self._current_syncer, self._changed, self._sync_error, self._log, clock=clock,
                                   hint_interval_ms=hint_interval_ms, recheck_ms=pending_recheck_ms)
        self.write_store = WriteStore(store, clock)
        self.actions = ActionService(store, self.write_store, lambda: self.account, lambda: self.hash,
                                     self._write_client)
        self.channel = ChannelService(store, self.write_store, hub, lambda: self.account, self._write_client,
                                       clock, self._log, self.config["agent_trigger_prefix"],
                                       self.config["agent_reply_suffix"])
        self.methods = {
            "status": self.status, "tools.list": self.tools_list, "tools.call": self.tools_call,
            "actions.list": self.actions_list, "actions.describe": self.actions_describe,
            "actions.do": self.actions_do,
            "inbox.collect": self.inbox_collect, "inbox.settle": self.inbox_settle,
            "inbox.reply": self.inbox_reply,
            "archive.changes": self.archive_changes, "thread.page": self.thread_page,
            "thread.media": self.thread_media, "archive.media": self.archive_media,
            "login.step": self.login_step, "logout": self.logout,
        }
        self.channel_methods = {"send": self.channel_send, "typing": self.channel_typing}

    # lifecycle

    def start(self):
        self._running = True
        try:
            attachments.cleanup_cache(self.store, self.clock())
        except Exception:
            pass
        threading.Thread(target=self._restore, name="traelite-restore", daemon=True).start()
        self.scheduler.start()
        self.channel.start()

    def stop(self):
        self._running = False
        self.channel.stop()
        self.scheduler.stop()
        if self.frontier is not None:
            self.frontier.shutdown()

    def _log(self, line):
        self.hub.log(redact.text(line, 400))

    def _restore(self):
        try:
            if not self.config_error:
                saved = self._load_secret()
                if saved and saved.get("cookie"):
                    self._begin(saved)
        except Exception as e:  # an unreadable secret is not a crash: the user signs in again
            self._log("restoring the sign-in failed: %s" % redact.error(e))
        finally:
            self.loaded.set()
            self.scheduler.wake()

    def _load_secret(self):
        with self._secret_lock:
            data = self.hub.call(SECRETS + "load", {"contribution": ID}).get("data")
        return json.loads(base64.b64decode(data)) if data else None

    def _normalize_saved(self, saved):
        """Accepts v1 {v:1,cookie,account_id,...} and fills the v2 fields without discarding the stable id."""
        if not isinstance(saved, dict) or not saved.get("cookie") or not saved.get("account_id"):
            return None
        out = dict(saved)
        out["v"] = SECRET_VERSION
        out["account_name"] = norm.one_line(str(out.get("account_name") or "TRAE Lite"), 40) or "TRAE Lite"
        if out.get("login_method") not in ("qr", "cookie"):
            out["login_method"] = "cookie"
        if not isinstance(out.get("saved_at"), int):
            out["saved_at"] = self.clock()
        return out

    def _save_secret(self, saved, renew=False):
        out = dict(saved)
        out["v"] = SECRET_VERSION
        out["saved_at"] = self.clock() if renew or not isinstance(out.get("saved_at"), int) else out["saved_at"]
        data = base64.b64encode(json.dumps(out, ensure_ascii=False).encode()).decode()
        with self._secret_lock:
            self.hub.call(SECRETS + "save", {"contribution": ID, "data": data})

    def _client(self, cookie, on_cookie=None):
        kw = {"organization_id": self.config["organization_id"], "enterprise_id": self.config["enterprise_id"]}
        if on_cookie is not None:
            kw["on_cookie"] = on_cookie
        return self.make_client(self.config["base_url"], cookie, **kw)

    def _begin(self, saved):
        saved = self._normalize_saved(saved)
        if saved is None:
            return
        client = self._client(saved["cookie"], on_cookie=self._cookie_renewed)
        install_card_observer(client, self.write_store, saved["account_id"], self._log)
        old = self.frontier
        if old is not None:
            old.shutdown()
            self.frontier = None
        with self._lock:
            self.session = saved
            self.syncer = Syncer(self.store, client, saved["account_id"], self.config, self._log, self.clock)
        if self._running and self.config["realtime_enabled"] and not self.config_error:
            manager = FrontierManager(
                client, self._frontier_hint, can_connect=self._frontier_allowed, log=self._log,
                enabled=True, ws_url=self.frontier_url, origin=self.origin, settings=self.frontier_settings,
                on_catch_up=self._frontier_catch_up)
            manager.router.account = saved["account_id"]
            manager.router.account_hash = acct_hash(saved["account_id"])
            manager.router.uid_hash = account_uid_hash(saved["account_id"])
            manager.router.space_account = self.config.get("organization_id") or "0"
            own_key = "self_user_id:" + saved["account_id"]
            manager.router.self_uid = lambda: self.store.meta(own_key)
            self.frontier = manager
            manager.start()

    def _cookie_renewed(self, cookie):
        """Called by the HTTP client after a code=0 answer merged a changed Set-Cookie. Saves only the current
        account's renewed cookie; failures are logged without the cookie value. Serialized with logout so a late
        renewal cannot recreate a secret after deletion."""
        with self._secret_lock:
            with self._lock:
                session = self.session
                if not session or session.get("cookie") == cookie:
                    return
                saved = dict(session)
                saved["cookie"] = cookie
                session["cookie"] = cookie
            try:
                self._save_secret(saved, renew=True)
            except Exception as e:
                self._log("saving the renewed cookie failed: %s" % type(e).__name__)

    def _frontier_hint(self, session_ids, need_index):
        self.scheduler.wake_hint(session_ids, need_index=need_index)

    def _frontier_catch_up(self):
        self.scheduler.wake_catch_up()

    def _frontier_allowed(self):
        syncer = self._current_syncer()
        if not self.session or not syncer:
            return False, "signed_out"
        if not self.config["realtime_enabled"]:
            return False, "disabled"
        c = syncer.circuit
        if c.blocked:
            return False, c.reason
        if not c.allowed():
            return False, c.reason or "backoff"
        return True, ""

    def _realtime_status(self):
        if not self.session or not self.syncer:
            reason = "signed_out"
            if self.session and not self.config["realtime_enabled"]:
                reason = "disabled"
            return {"realtime": "polling", "realtime_reason": reason, "realtime_failures": 0, "realtime_event": ""}
        if not self.config["realtime_enabled"]:
            return {"realtime": "polling", "realtime_reason": "disabled", "realtime_failures": 0, "realtime_event": ""}
        if self.frontier is not None:
            out = dict(self.frontier.status())
            at = out.pop("last_event_at_ms", 0)
            if at:
                out["last_event"] = norm.rfc3339(at)
            return out
        return {"realtime": "polling", "realtime_reason": "starting", "realtime_failures": 0, "realtime_event": ""}

    def _write_client(self):
        with self._lock:
            return self.syncer.client if self.syncer is not None else None

    def _current_syncer(self):
        with self._lock:
            return self.syncer

    def _changed(self, scope):
        self.ever_ok = True
        self.channel.wake()
        self.hub.emit("connector.changed", {"contribution": ID, "scope": scope})

    def _sync_error(self, e):
        self.last_error = e
        if e.kind in ("auth", "challenge", "forbidden", "paused") and self.frontier is not None:
            self.frontier.suspend(e.kind)
        if e.kind in ("auth", "challenge", "forbidden", "rate_limited"):
            self.hub.emit("connector.changed", {"contribution": ID, "scope": "inbox"})

    @property
    def account(self):
        s = self.session
        return s["account_id"] if s else ""

    @property
    def hash(self):
        return acct_hash(self.account) if self.account else ""

    # status

    def _state(self):
        """(state, reason, error, guide) from memory."""
        if self.config_error:
            return "not_configured", None, "TRAE Lite 还没配置好：%s。" % self.config_error, [
                "打开 设置 → 连接器 → TRAE Lite", "base_url 填 https://lite.trae.cn 后保存。"]
        if not self.session or not self.syncer:
            if not self.loaded.is_set():
                return "not_signed_in", None, "正在读取已保存的登录。", []
            return "not_signed_in", None, "还没有登录 TRAE Lite。", [
                "在浏览器登录 lite.trae.cn，打开开发者工具 → 网络，复制任一 /api/ 请求的 Cookie 请求头。",
                "打开 设置 → 连接器 → TRAE Lite → 登录，粘贴 Cookie。"]
        c = self.syncer.circuit
        if c.reason == "auth":
            return "not_signed_in", "auth_expired", "TRAE 登录已过期，请重新导入 Cookie。", [
                "在浏览器重新登录 lite.trae.cn 并复制新的 Cookie 请求头。", "打开 设置 → 连接器 → TRAE Lite → 重新登录，粘贴后提交。"]
        if c.reason == "challenge":
            return "rate_limited", "challenge", "TRAE 要求完成安全验证，已暂停同步。", [
                "在浏览器打开 lite.trae.cn 完成验证。", "打开 设置 → 连接器 → TRAE Lite → 重新登录，Cookie 留空直接提交以重检。"]
        if c.reason == "forbidden":
            return "no_permission", "forbidden", "TRAE 拒绝了这个账号的访问（403），已停止自动重试。", [
                "确认该账号能在浏览器正常打开对应工作空间；组织空间需在配置里填对 organization_id。",
                "处理后到 设置 → 连接器 → TRAE Lite → 重新登录，Cookie 留空提交以重检。"]
        if c.reason == "paused":
            return "rate_limited", "rate_limited", "TRAE 多次限流，已暂停同步。", [
                "稍后到 设置 → 连接器 → TRAE Lite → 重新登录，Cookie 留空提交以恢复。"]
        if c.reason == "rate_limited":
            return "rate_limited", "rate_limited", "TRAE 限流，稍后自动重试。", []
        if c.reason in ("offline", "changed"):
            reason = "upstream_changed" if c.reason == "changed" else "offline"
            msg = "TRAE 返回了无法识别的数据，正在退避重试。" if reason == "upstream_changed" else "暂时连不上 TRAE，正在退避重试。"
            if self.syncer.last_sync or self.ever_ok:
                return "ok", reason, msg, ["数据可能不是最新：" + msg]
            return "error", reason, msg, []
        return "ok", None, "", []

    def _stale(self):
        if not self.syncer:
            return True
        last = self.syncer.last_sync
        return (not last or self.clock() - last > 2 * EVERY["index"] * 1000
                or bool(self.syncer.circuit.reason))

    def status(self, p):
        state, _, error, guide = self._state()
        out = {"state": state}
        if self.session:
            out["account"] = self.session.get("account_name") or "TRAE Lite"
            out["via"] = "扫码登录" if self.session.get("login_method") == "qr" else "Cookie 导入"
        out.update(self._realtime_status())
        if error:
            out["error"] = error
        if guide:
            out["guide"] = guide
        if self.syncer and self.syncer.last_sync:
            out["last_sync"] = norm.rfc3339(self.syncer.last_sync)
        return out

    # tools

    def tools_list(self, p):
        return {"tools": ADVERTISED}

    def tools_call(self, p):
        name = p.get("name")
        if name not in _TOOL_SCHEMAS:
            raise RpcError("没有这个工具：%s" % redact.text(str(name), 60), "invalid_params")
        args = check_args(name, p.get("args"))
        if name != "traelite_status":
            state, reason, error, _ = self._state()
            if state in ("not_configured", "not_signed_in"):
                raise RpcError(error, "not_signed_in")
        out = {"schema_version": SCHEMA_VERSION, "generated_at": norm.rfc3339(self.clock()),
               "last_sync": norm.rfc3339(self.syncer.last_sync) if self.syncer else None, "stale": self._stale()}
        result = getattr(self, "_tool_" + name[len("traelite_"):])(args)
        images = None
        if isinstance(result, tuple):
            result, images = result
        out.update(result)
        answer = {"text": json.dumps(out, ensure_ascii=False, separators=(",", ":"))}
        if images:
            answer["images"] = images
        return answer

    # actions and inbox replies: the write logic lives in actions.py

    def actions_list(self, p):
        """The write actions as advertised: like tools.list, the hub holds answers to snake_case keys, so the
        schema leaves out additionalProperties/min*/max* (validate_action still enforces all of them)."""
        out = []
        for t in self.actions.actions_list(p)["tools"]:
            schema = t["input_schema"]
            props = {k: _with_limits(k, v) for k, v in (schema.get("properties") or {}).items()}
            out.append(dict(t, description=t["description"] + " 未知参数会被拒绝。",
                            input_schema=_advertised(dict(schema, properties=props))))
        return {"tools": out}

    def actions_describe(self, p):
        return self.actions.describe(p)

    def actions_do(self, p):
        return self.actions.do(p)

    def inbox_reply(self, p):
        return self.actions.inbox_reply(p)

    def channel_send(self, p):
        return self.channel.channel_send(p)

    def channel_typing(self, p):
        return self.channel.channel_typing(p)

    def _tool_status(self, a):
        state, reason, error, guide = self._state()
        out = {"state": state, "degraded": bool(reason), "reason": reason, "error": error or None,
               "retry_at": None, "account": (self.session or {}).get("account_name"), "guide": guide}
        out.update(self._realtime_status())
        if self.syncer:
            c = self.syncer.circuit
            out["retry_at"] = norm.rfc3339(c.retry_at) if c.retry_at else None
            acct = self.account
            out["counts"] = self.store.counts(acct)
            ack = int(self.store.meta("archive_ack_seq:" + acct, "0") or 0)
            lag = self.store.one("SELECT COUNT(*) FROM messages WHERE account_id=? AND seq>?", (acct, ack))[0]
            out["archive"] = {"lag": lag, "ack_seq": ack}
            total = self.store.one("SELECT COUNT(*) FROM groups WHERE account_id=? AND in_scope=1", (acct,))[0]
            done = self.store.one("SELECT COUNT(*) FROM groups WHERE account_id=? AND in_scope=1 AND history_done=1",
                                  (acct,))[0]
            out["backfill"] = {"running": self.syncer.backfill["running"], "groups_done": done, "groups_total": total,
                               "current_group_id": self.syncer.backfill["current_group_id"] or None}
            out["requests"] = getattr(self.syncer.client, "calls", 0)
        return out

    def _group_item(self, g):
        return {
            "group_id": g["group_id"], "title": g["title"], "kind": g["kind"],
            "workspace": {"workspace_id": g["workspace_id"], "name": g["workspace_name"]} if g["workspace_id"] else None,
            "is_pinned": bool(g["is_pinned"]), "is_project": bool(g["is_project"]), "in_scope": bool(g["in_scope"]),
            "muted": g["muted"], "unread_events": g["unread"], "running": bool(g["running"]),
            "waiting_confirmation": bool(g["at_message_id"]),
            "last_message_at": norm.rfc3339(g["last_message_at_ms"]),
            "last_message_preview": norm.one_line(g["last_message_preview"], norm.PREVIEW_MOST),
            "history_done": bool(g["history_done"]), "history_watermark_at": norm.rfc3339(g["history_watermark_at_ms"]),
            "url": norm.safe_link(g["url"], self.origin),
            "workspace_url": norm.safe_link(norm.link_workspace(self.origin, g["workspace_id"]), self.origin) or None,
            "thread": group_thread(self.hash, g["group_id"]),
        }

    def _tool_groups(self, a):
        sql = "SELECT * FROM groups WHERE account_id=?"
        args = [self.account]
        if a.get("pinned_only"):
            sql += " AND is_pinned=1"
        if a.get("project_only"):
            sql += " AND is_project=1"
        if a.get("query"):
            sql += " AND (instr(lower(title), lower(?))>0 OR instr(lower(workspace_name), lower(?))>0)"
            args += [a["query"], a["query"]]
        off, lim = _offset(a.get("cursor")), a["limit"]
        rows = self.store.all(sql + " ORDER BY is_pinned DESC, last_message_at_ms DESC, group_id LIMIT ? OFFSET ?",
                              args + [lim + 1, off])
        more = len(rows) > lim
        return {"items": [self._group_item(dict(r)) for r in rows[:lim]], "has_more": more,
                "next_cursor": "o:%d" % (off + lim) if more else None}

    def _extra_ids(self, m):
        try:
            extra = json.loads(m.get("extra_json") or "{}")
        except (ValueError, TypeError):
            return {}
        ids = dict(extra.get("ids")) if isinstance(extra, dict) and isinstance(extra.get("ids"), dict) else {}
        # v1 kept only pending.key; recover the two ids without copying card content into link ids.
        pending = extra.get("pending") if isinstance(extra, dict) else None
        if isinstance(pending, list):
            for p in pending:
                if not isinstance(p, dict):
                    continue
                key = p.get("key") or ""
                ids.setdefault("interrupt_id", p.get("interrupt_id") or
                               (key[5:] if key.startswith("card:") else ""))
                ids.setdefault("question_id", p.get("question_id") or
                               (key[2:] if key.startswith("q:") else ""))
                if ids.get("interrupt_id") or ids.get("question_id"):
                    break
        return ids

    def _pending_ids(self, p):
        iid = p.get("interrupt_id") or ""
        qid = p.get("question_id") or ""
        request_id = p.get("request_id") or ""
        if not iid and p.get("source") == "card" and "#card:" in request_id:
            iid = request_id.rsplit("#card:", 1)[1]
        if not qid and "#q:" in request_id:
            qid = request_id.rsplit("#q:", 1)[1]
        return iid, qid

    def _message_deeplink(self, m, g=None):
        g = g or {}
        ids = self._extra_ids(m)
        ids.update({
            "session_id": g.get("group_id") or m.get("group_id") or "",
            "conversation_id": m.get("thread_id") or ids.get("conversation_id") or "",
            "message_id": m.get("message_id") or "",
            "agent_id": (m.get("sender_id") if m.get("sender_kind") == "agent" else "") or g.get("claw_id") or "",
            "workspace_id": g.get("workspace_id") or "",
        })
        base = norm.safe_link(m.get("url") or "", self.origin) or norm.safe_link(g.get("url") or "", self.origin)
        return norm.deeplink(self.origin, self.config, base, ids)

    def _pending_deeplink(self, p, g=None):
        g = g if g is not None else (self.store.group(self.account, p.get("group_id") or "") or {})
        agent_id = p.get("agent_id") or ""
        if agent_id.startswith("session:"):
            agent_id = g.get("claw_id") or ""
        interrupt_id, question_id = self._pending_ids(p)
        ids = {
            "session_id": p.get("group_id") or "",
            "conversation_id": p.get("conversation_id") or "",
            "message_id": p.get("message_id") or "",
            "interrupt_id": interrupt_id,
            "question_id": question_id,
            "turn_id": p.get("turn_id") or "",
            "task_id": p.get("task_id") or "",
            "agent_id": agent_id,
            "workspace_id": g.get("workspace_id") or "",
        }
        base = norm.safe_link(p.get("url") or "", self.origin) or norm.safe_link(g.get("url") or "", self.origin)
        return norm.deeplink(self.origin, self.config, base, ids)

    def _attachment_items(self, rows, thread=False):
        out = []
        for a in rows or []:
            item = {"kind": a["kind"], "ref": attachments.ref_for(a["message_id"], a["key"]),
                    "name": a["name"], "mime": a["mime"]}
            if a["size"] is not None or not thread:
                item["size"] = a["size"]
            if not thread:
                item.update({"id": a["key"], "downloadable": bool(a["downloadable"]),
                             "is_reference": bool(a["is_reference"])})
            out.append(item)
        return out

    def _attachment_map(self, rows):
        result = {}
        for a in self.store.attachments_for_owners(self.account, [m["message_id"] for m in rows]):
            result.setdefault((a["group_id"], a["owner_message_id"]), []).append(a)
        return result

    def _message_item(self, m, g=None, attachment_rows=None):
        link = self._message_deeplink(m, g)
        item = {"message_id": m["message_id"], "thread_id": m["thread_id"], "parent_id": m["parent_id"],
                "sender": {"id": m["sender_id"], "name": m["sender_name"], "kind": m["sender_kind"]},
                "mine": bool(m["mine"]), "mentioned": bool(m["mentioned"]), "mentioned_all": bool(m["mentioned_all"]),
                "type": m["type"], "text": m["text"], "sent_at": norm.rfc3339(m["sent_at_ms"]),
                "attachments": self._attachment_items(attachment_rows),
                "url": link["url"], "url_precision": link["url_precision"]}
        if link.get("url_precision_reason"):
            item["url_precision_reason"] = link["url_precision_reason"]
        return item

    def _tool_get_attachment(self, a):
        try:
            return self.attachments.tool(a["ref"], a.get("want_text", True))
        except attachments.AttachmentError as e:
            raise RpcError(e.message, e.code)

    def _media_result(self, p, most):
        ref = p.get("ref")
        if not isinstance(ref, str) or not ref or len(ref) > 300:
            raise RpcError("附件引用无效", "invalid_params")
        try:
            mime, data = self.attachments.media(ref, most)
        except attachments.AttachmentError as e:
            raise RpcError(e.message, e.code)
        return {"mime": mime, "data": data}

    def thread_media(self, p):
        return self._media_result(p, attachments.THREAD_MEDIA_BYTES)

    def archive_media(self, p):
        return self._media_result(p, attachments.ARCHIVE_MEDIA_BYTES)

    def _page(self, group_id, topic, before, limit):
        sql = "SELECT * FROM messages WHERE account_id=? AND scope='group' AND group_id=?"
        args = [self.account, group_id]
        if topic:
            sql += " AND thread_id=?"
            args.append(topic)
        if before:
            sql += " AND (sent_at_ms<? OR (sent_at_ms=? AND seq<?))"
            args += [before[0], before[0], before[1]]
        rows = self.store.all(sql + " ORDER BY sent_at_ms DESC, seq DESC LIMIT ?", args + [limit + 1])
        more = len(rows) > limit
        rows = [dict(r) for r in rows[:limit]][::-1]
        key = "v1:%d:%d" % (rows[0]["sent_at_ms"], rows[0]["seq"]) if more and rows else None
        return rows, key

    def _tool_messages(self, a):
        g = self.store.group(self.account, a["group_id"])
        if g is None:
            raise RpcError("没有这个会话（先用 traelite_groups 查 group_id）", "invalid_params")
        rows, key = self._page(g["group_id"], a.get("topic_id") or "", _before(a.get("before")), a["limit"])
        amap = self._attachment_map(rows)
        return {"group": {"group_id": g["group_id"], "title": g["title"], "url": norm.safe_link(g["url"], self.origin)},
                "messages": [self._message_item(m, g, amap.get((g["group_id"], m["message_id"]))) for m in rows],
                "before": key, "has_more": key is not None}

    def _pending_item(self, p):
        link = self._pending_deeplink(p)
        interrupt_id, question_id = self._pending_ids(p)
        item = {"request_id": p["request_id"], "source": p["source"], "kind": p["kind"], "title": p["title"],
                "detail": p["detail"], "group_id": p["group_id"], "message_id": p["message_id"],
                "conversation_id": p["conversation_id"], "interrupt_id": interrupt_id,
                "question_id": question_id, "turn_id": p["turn_id"], "task_id": p["task_id"],
                "requested_at": norm.rfc3339(p["requested_at_ms"]),
                "expires_at": norm.rfc3339(p["expires_at_ms"]) if p["expires_at_ms"] else None,
                "url": link["url"], "url_precision": link["url_precision"]}
        if link.get("url_precision_reason"):
            item["url_precision_reason"] = link["url_precision_reason"]
        return item

    def _tool_agents(self, a):
        sql = "SELECT * FROM agents WHERE account_id=?"
        args = [self.account]
        if a["state"] != "all":
            sql += " AND state=?"
            args.append(a["state"])
        if a.get("project_id"):
            sql += (" AND (project_id=? OR agent_id IN (SELECT agent_id FROM agent_pending WHERE account_id=? AND "
                    "status='pending' AND group_id=?))")
            args += [a["project_id"], self.account, a["project_id"]]
        off, lim = _offset(a.get("cursor")), a["limit"]
        rows = self.store.all(sql + " ORDER BY (state='waiting_confirmation') DESC, last_active_at_ms DESC, agent_id "
                              "LIMIT ? OFFSET ?", args + [lim + 1, off])
        items = []
        for r in rows[:lim]:
            r = dict(r)
            pend = [self._pending_item(p) for p in self.store.open_pending(self.account, r["agent_id"])]
            items.append({
                "agent_id": r["agent_id"], "name": r["name"],
                "project": {"project_id": r["project_id"], "name": r["project_name"]} if r["project_id"] else None,
                "framework": r["framework"] or None, "deploy_type": r["deploy_type"] or None,
                "state": r["state"], "state_raw": r["state_raw"] or None,
                "last_active_at": norm.rfc3339(r["last_active_at_ms"]), "url": norm.safe_link(r["url"], self.origin),
                "blocker": {"code": r["blocker_code"], "message": r["blocker_message"],
                            "since": norm.rfc3339(r["blocker_since_ms"])} if r["blocker_code"] else None,
                "pending_confirmation": pend[-1] if pend else None, "pending_count": len(pend),
                "pending_confirmations": pend,
            })
        more = len(rows) > lim
        return {"items": items, "has_more": more, "next_cursor": "o:%d" % (off + lim) if more else None}

    def _tool_pending(self, a):
        rows = self.store.open_pending(self.account)
        if a.get("project_id"):
            pid = a["project_id"]
            ws = {r["group_id"] for r in self.store.all("SELECT group_id FROM groups WHERE account_id=? AND workspace_id=?",
                                                        (self.account, pid))}
            rows = [p for p in rows if pid in (p["project_id"], p["group_id"]) or p["group_id"] in ws]
        off, lim = _offset(a.get("cursor")), a["limit"]
        now = self.clock()
        items = []
        for p in rows[off:off + lim]:
            pi = self._pending_item(p)
            item = {
                "agent_id": p["agent_id"], "agent_name": p["agent_name"],
                "project": {"project_id": p["project_id"], "name": p["project_name"]} if p["project_id"] else None,
                "pending_confirmation": pi, "url": pi["url"], "open_url": None,
                "message_id": pi["message_id"], "conversation_id": pi["conversation_id"],
                "interrupt_id": pi["interrupt_id"], "url_precision": pi["url_precision"],
                "age_seconds": max(0, (now - p["requested_at_ms"]) // 1000),
                "inbox_thread": "u:%s:a:%s" % (self.hash, q(p["agent_id"]))}
            if pi.get("url_precision_reason"):
                item["url_precision_reason"] = pi["url_precision_reason"]
            items.append(item)
        more = off + lim < len(rows)
        return {"items": items, "pending_total": len(rows), "has_more": more,
                "next_cursor": "o:%d" % (off + lim) if more else None}

    def _tool_interrupt_card(self, a):
        return self.actions.interrupt_card(a)

    # inbox

    def _approval_things(self, now):
        """One item per Agent with requests waiting; done=read once they are all handled."""
        things = []
        acct, h = self.account, self.hash
        rules = self.config["triage_rules"]
        agents = {r["agent_id"]: dict(r) for r in self.store.all("SELECT * FROM agents WHERE account_id=?", (acct,))}
        open_by_agent = {}
        for p in self.store.open_pending(acct):
            open_by_agent.setdefault(p["agent_id"], []).append(p)
        with self.store.tx() as db:
            for agent_id, pend in open_by_agent.items():
                a = agents.get(agent_id) or {"name": "", "inbox_epoch": 0, "url": ""}
                thread = "u:%s:a:%s" % (h, q(agent_id))
                newest = max(pend, key=lambda p: (p["requested_at_ms"], p["request_id"]))
                links = {p["request_id"]: self._pending_deeplink(p) for p in pend}
                name = a["name"] or "TRAE Agent"
                lines = ["%s 在 TRAE 等待本人确认（%d 条）：" % (name, len(pend))]
                for p in pend:
                    mins = max(0, (now - p["requested_at_ms"]) // 60000)
                    link = links[p["request_id"]]
                    lines.append("- [%s] %s（已等待 %d 分钟）%s\n  %s\n  链接（%s）：%s" % (
                        p["kind"] or "confirm", p["title"], mins, "", norm.one_line(p["detail"], 300),
                        norm.precision_zh(link["url_precision"]), link["url"]))
                lines.append("如需在 Persona 中提交，先用 traelite_interrupt_card 核对选项，再调用每次确认的 "
                             "traelite_respond_interrupt；也可以把链接交给用户到 TRAE 处理。")
                last = "p:%d:%s" % (a["inbox_epoch"], newest["request_id"])
                newest_link = links[newest["request_id"]]
                things.append({
                    "thread": thread, "kind": "approval", "label": "TRAE 待确认", "title": "%s 等待你确认" % name,
                    "sender": name, "preview": norm.one_line(newest["title"], norm.PREVIEW_MOST),
                    "context": "\n".join(lines), "at": norm.rfc3339(newest["requested_at_ms"]), "last": last,
                    "url": newest_link["url"] or norm.safe_link(a["url"], self.origin),
                    "can_reply": False, "tier": "action", "rules": rules, "extra": {"rule_tier": "action"},
                    "tags": [{"key": "traelite.url_precision", "value": newest_link["url_precision"]}]})
                self._inbox_open(db, thread, "approval", last, newest["requested_at_ms"], now)
            # Agents whose requests are all handled: done once, kept 24 hours
            for r in db.execute("SELECT * FROM inbox_state WHERE account_id=? AND kind='approval'", (acct,)).fetchall():
                agent_id = unq(r["thread"].rsplit(":a:", 1)[-1])
                if agent_id in open_by_agent:
                    continue
                if r["is_open"]:
                    db.execute("UPDATE inbox_state SET is_open=0, done_reason='read', done_at_ms=?, updated_at_ms=? "
                               "WHERE thread=?", (now, now, r["thread"]))
                    done_at = now
                else:
                    done_at = r["done_at_ms"]
                if now - done_at <= DONE_KEPT_MS:
                    things.append({"thread": r["thread"], "kind": "approval", "done": "read", "last": r["last_key"],
                                   "at": norm.rfc3339(r["last_at_ms"]) or norm.rfc3339(done_at),
                                   "extra": {"rule_tier": "action"}})
        return things

    def _inbox_open(self, db, thread, kind, last, at_ms, now):
        db.execute("INSERT INTO inbox_state(thread,account_id,kind,activity_key,last_key,last_at_ms,is_open,done_reason,"
                   "done_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,1,'',0,?) ON CONFLICT(thread) DO UPDATE SET "
                   "last_key=excluded.last_key, last_at_ms=excluded.last_at_ms, is_open=1, done_reason='', done_at_ms=0, "
                   "updated_at_ms=excluded.updated_at_ms", (thread, self.account, kind, thread, last, at_ms, now))

    def _group_wanted(self, g):
        mode = self.config["inbox_mode"]
        if mode == "all":
            return "all"
        if mode == "projects" and (g["is_project"] or g["is_pinned"]):
            return "all"
        return "mentions"

    def _group_things(self, now):
        """One thing per main conversation or topic; candidates, context and state never cross those boundaries."""
        things = []
        acct, h = self.account, self.hash
        rules = self.config["triage_rules"]
        pending_msgs = {r["message_id"] for r in self.store.all(
            "SELECT message_id FROM agent_pending WHERE account_id=? AND status='pending'", (acct,))}
        with self.store.tx() as db:
            states_by_group = {}
            for r in db.execute("SELECT thread FROM inbox_state WHERE account_id=? AND kind='group'", (acct,)):
                parsed = parse_group_thread(r["thread"], h)
                if parsed is not None:
                    states_by_group.setdefault(parsed[0], set()).add(parsed[1])
            for g in db.execute("SELECT * FROM groups WHERE account_id=? AND in_scope=1", (acct,)).fetchall():
                g = dict(g)
                gid = g["group_id"]
                mine_by_topic = {}
                for r in db.execute(
                        "SELECT thread_id, MAX(sent_at_ms) FROM messages WHERE account_id=? AND scope='group' AND "
                        "group_id=? AND mine=1 GROUP BY thread_id", (acct, gid)).fetchall():
                    mine_by_topic[r[0] or ""] = r[1]
                sql = ("SELECT * FROM messages WHERE account_id=? AND scope='group' AND group_id=? AND mine=0 AND "
                       "type<>'SYSTEM' AND discovery IN ('live','gap') AND seq>? AND sent_at_ms>?")
                args = [acct, gid, g["inbox_baseline_seq"], now - INBOX_WINDOW_MS]
                if self._group_wanted(g) == "mentions":
                    sql += " AND (mentioned=1 OR mentioned_all=1)"
                cands_by_topic = {}
                for m in db.execute(sql + " ORDER BY sent_at_ms, seq", args).fetchall():
                    m = dict(m)
                    if m["message_id"] in pending_msgs:
                        continue
                    topic = m["thread_id"] or ""
                    # An owner reply settles only the main conversation or topic that contains it.
                    if m["sent_at_ms"] <= mine_by_topic.get(topic, 0):
                        continue
                    cands_by_topic.setdefault(topic, []).append(m)
                topics = set(cands_by_topic) | states_by_group.get(gid, set())
                for topic in sorted(topics):
                    thread = group_thread(h, gid, topic)
                    cands = cands_by_topic.get(topic, [])
                    state = db.execute("SELECT * FROM inbox_state WHERE thread=?", (thread,)).fetchone()
                    mine = mine_by_topic.get(topic, 0)
                    if cands:
                        newest = cands[-1]
                        recent = [dict(m) for m in db.execute(
                            "SELECT * FROM messages WHERE account_id=? AND scope='group' AND group_id=? AND "
                            "thread_id=? ORDER BY sent_at_ms DESC, seq DESC LIMIT ?",
                            (acct, gid, topic, CONTEXT_LINES)).fetchall()][::-1]
                        ctx = ["%s · %s" % (g["workspace_name"] or "TRAE", g["title"])]
                        for m in recent:
                            who = "我（自己说的，不归类）" if m["mine"] else (m["sender_name"] or "成员")
                            ctx.append("%s: %s%s" % (who, norm.one_line(m["text"], 400),
                                                     "" if m["mine"] else " (id=%s)" % m["message_id"]))
                        direct = any(m["mentioned"] for m in cands)
                        at_all = any(m["mentioned_all"] for m in cands)
                        mention = direct or at_all
                        last = "m:%d" % newest["seq"]
                        thing = {
                            "thread": thread, "kind": "mention" if mention else "group",
                            "label": "TRAE Agent 私聊" if g["is_agent_dm"] else "TRAE 项目群", "title": g["title"],
                            "sender": newest["sender_name"], "preview": norm.one_line(newest["text"], norm.PREVIEW_MOST),
                            "context": "\n".join(ctx), "at": norm.rfc3339(newest["sent_at_ms"]), "last": last,
                            "url": norm.safe_link(g["url"], self.origin), "can_reply": True, "rules": rules,
                            "extra": {"rule_tier": "action" if mention else ("fyi" if g["is_project"] or g["is_pinned"]
                                                                             else "noise")}}
                        # @all alone is not a direct mention; last_text is the newest message, not the whole context.
                        if direct:
                            thing["mentioned"] = True
                        if newest["text"]:
                            thing["last_text"] = newest["text"][:norm.TEXT_MOST]
                        things.append(thing)
                        self._inbox_open(db, thread, "group", last, newest["sent_at_ms"], now)
                    elif state is not None:
                        if state["is_open"] and mine and mine >= state["last_at_ms"]:
                            db.execute("UPDATE inbox_state SET is_open=0, done_reason='replied', done_at_ms=?, "
                                       "updated_at_ms=? WHERE thread=?", (now, now, thread))
                            state = db.execute("SELECT * FROM inbox_state WHERE thread=?", (thread,)).fetchone()
                        if not state["is_open"] and state["done_reason"] and now - state["done_at_ms"] <= DONE_KEPT_MS:
                            things.append({"thread": thread, "kind": "group", "done": state["done_reason"],
                                           "last": state["last_key"], "at": norm.rfc3339(state["last_at_ms"]),
                                           "can_reply": True, "extra": {"rule_tier": "fyi"}})
        return things

    def inbox_collect(self, p):
        if not self.session or not self.syncer:
            return {"things": []}
        now = self.clock()
        return {"things": self._approval_things(now) + self._group_things(now)}

    def inbox_settle(self, p):
        threads = p.get("threads")
        if not isinstance(threads, list):
            raise RpcError("threads 必须是数组", "invalid_params")
        settled = {}
        if not self.session or not self.syncer or self.syncer.circuit.reason:
            return {"settled": settled}  # a sync that is failing settles nothing
        acct, h = self.account, self.hash
        for t in threads[:1000]:
            if not isinstance(t, str) or not t.startswith("u:"):
                continue
            parts = t.split(":")
            if len(parts) < 4:
                continue
            if parts[1] != h:
                settled[t] = "read"  # another account's item
                continue
            what, key = parts[2], unq(parts[3])
            if what == "a":
                if not self.store.open_pending(acct, key):
                    settled[t] = "read"
            elif what == "g":
                parsed = parse_group_thread(t)
                if parsed is None:
                    continue
                key = parsed[0]
                g = self.store.group(acct, key)
                if g is None or not g["in_scope"]:
                    settled[t] = "read"
                    continue
                st = self.store.one("SELECT * FROM inbox_state WHERE thread=?", (t,))
                if st is not None and not st["is_open"] and st["done_reason"]:
                    settled[t] = st["done_reason"]
        return {"settled": settled}

    # archive

    def archive_changes(self, p):
        cursor = p.get("cursor") or ""
        if not isinstance(cursor, str):
            raise RpcError("cursor 必须是字符串", "invalid_params")
        limit = p.get("limit") or ARCHIVE_DEFAULT
        if not isinstance(limit, int) or isinstance(limit, bool):
            raise RpcError("limit 必须是整数", "invalid_params")
        limit = max(1, min(limit, ARCHIVE_MOST))
        after, h = 0, self.hash
        if cursor:
            parts = cursor.split(":")
            if len(parts) != 3 or parts[0] != "v1" or not parts[2].isdigit() or len(parts[1]) != 16:
                raise RpcError("archive cursor 无效", "invalid_params")
            if h and parts[1] == h:
                after = int(parts[2])
                with self.store.tx() as db:
                    if after > int(self.store.meta("archive_ack_seq:" + self.account, "0") or 0):
                        self.store.set_meta("archive_ack_seq:" + self.account, after, db)
        if not self.session:
            return {"batches": [], "next": cursor, "more": False}
        rows = self.store.all("SELECT * FROM messages WHERE account_id=? AND scope='group' AND seq>? ORDER BY seq LIMIT ?",
                              (self.account, after, limit + 1))
        more = len(rows) > limit
        rows = rows[:limit]
        if not rows:
            return {"batches": [], "next": cursor, "more": False}
        amap = self._attachment_map(rows)
        groups, order = {}, []
        for m in rows:
            m = dict(m)
            arows = amap.get((m["group_id"], m["message_id"]), [])
            refs = [attachments.ref_for(a["message_id"], a["key"]) for a in arows]
            if not m["text"] and not refs:
                continue
            if m["group_id"] not in groups:
                g = self.store.group(self.account, m["group_id"]) or {"title": "", "is_agent_dm": 0, "muted": -1,
                                                                      "url": "", "last_message_at_ms": 0,
                                                                      "workspace_id": "", "claw_id": ""}
                chat = {"id": "%s:%s" % (h, m["group_id"]), "name": g["title"] or m["group_id"],
                        "kind": "dm" if g["is_agent_dm"] else "group", "url_precision": "conversation"}
                if g["is_agent_dm"]:
                    chat["bot"] = True
                if g["muted"] in (0, 1):
                    chat["muted"] = bool(g["muted"])
                if g["last_message_at_ms"]:
                    chat["updated_at"] = norm.rfc3339(g["last_message_at_ms"])
                url = norm.safe_link(g["url"], self.origin)
                if url:
                    chat["source_url"] = url
                groups[m["group_id"]] = {"chat": chat, "messages": []}
                order.append(m["group_id"])
            item = {
                "id": m["message_id"], "position": m["upstream_position"] or str(m["seq"]),
                "sender_id": m["sender_id"], "sender_name": m["sender_name"] or ("我" if m["mine"] else ""),
                "mine": bool(m["mine"]), "mentioned": bool(m["mentioned"]), "mentioned_all": bool(m["mentioned_all"]),
                "type": m["type"], "text": m["text"], "at": norm.rfc3339(m["sent_at_ms"])}
            if refs:
                item["media"] = refs
            if m["sender_kind"] == "agent":
                item["sender_type"] = "agent"
            elif m["sender_kind"] == "person":
                item["sender_type"] = "user"
            groups[m["group_id"]]["messages"].append(item)
        return {"batches": [groups[g] for g in order], "next": "v1:%s:%d" % (h, rows[-1]["seq"]), "more": more}

    # threads

    def thread_page(self, p):
        thread = p.get("thread")
        if not isinstance(thread, str) or not thread.startswith("u:"):
            raise RpcError("没有这个会话")
        limit = p.get("limit") or THREAD_DEFAULT
        if not isinstance(limit, int) or isinstance(limit, bool):
            raise RpcError("limit 必须是整数", "invalid_params")
        limit = max(1, min(limit, THREAD_MOST))
        before = _before(p.get("before") or "")
        parts = thread.split(":")
        if len(parts) not in (4, 6) or parts[1] != self.hash or not self.session:
            raise RpcError("没有这个会话")
        what, key = parts[2], unq(parts[3])
        if what == "g":
            parsed = parse_group_thread(thread, self.hash)
            if parsed is None:
                raise RpcError("没有这个会话")
            key, topic = parsed
            g = self.store.group(self.account, key)
            if g is None:
                raise RpcError("没有这个会话")
            rows, nxt = self._page(key, topic, before, limit)
            amap = self._attachment_map(rows)
            messages = []
            for m in rows:
                link = self._message_deeplink(m, g)
                item = {"id": m["message_id"], "at": norm.rfc3339(m["sent_at_ms"]),
                        "sender": {"id": m["sender_id"], "name": m["sender_name"] or ("我" if m["mine"] else "成员")},
                        "mine": bool(m["mine"]), "event": m["type"] == "SYSTEM", "text": m["text"],
                        "url": link["url"], "url_precision": link["url_precision"]}
                if link.get("url_precision_reason"):
                    item["url_precision_reason"] = link["url_precision_reason"]
                media = self._attachment_items(amap.get((g["group_id"], m["message_id"])), thread=True)
                if media:
                    item["media"] = media
                messages.append(item)
            out = {"chat": {"id": thread, "name": g["title"] or key, "kind": "dm" if g["is_agent_dm"] else "group",
                            "url": norm.safe_link(g["url"], self.origin), "reply": "traelite_reply_message"},
                   "messages": messages}
            if nxt:
                out["before"] = nxt
            return out
        if what == "a":
            a = self.store.one("SELECT * FROM agents WHERE account_id=? AND agent_id=?", (self.account, key))
            if a is None:
                raise RpcError("没有这个会话")
            rows = [dict(r) for r in self.store.all(
                "SELECT rowid AS rid, * FROM agent_pending WHERE account_id=? AND agent_id=? ORDER BY requested_at_ms DESC, "
                "rowid DESC", (self.account, key))]
            if before:
                rows = [r for r in rows if (r["requested_at_ms"], r["rid"]) < before]
            more = len(rows) > limit
            rows = rows[:limit][::-1]
            out = {"chat": {"id": thread, "name": a["name"] or "TRAE Agent", "kind": "channel",
                            "url": norm.safe_link(a["url"], self.origin)},
                   "messages": []}
            for r in rows:
                pi = self._pending_item(r)
                item = {"id": r["request_id"], "at": norm.rfc3339(r["requested_at_ms"]),
                        "sender": {"id": key, "name": a["name"] or "TRAE Agent"}, "event": True,
                        "text": "[%s] %s\n%s" % ("待确认" if r["status"] == "pending" else "已处理", r["title"],
                                                 r["detail"]),
                        "url": pi["url"], "url_precision": pi["url_precision"],
                        "message_id": pi["message_id"], "interrupt_id": pi["interrupt_id"]}
                if pi.get("url_precision_reason"):
                    item["url_precision_reason"] = pi["url_precision_reason"]
                out["messages"].append(item)
            if more and rows:
                out["before"] = "v1:%d:%d" % (rows[0]["requested_at_ms"], rows[0]["rid"])
            return out
        raise RpcError("没有这个会话")

    # sign-in

    def _prompt(self, error=""):
        out = {"step": "cookie", "fields": [
            {"name": "cookie", "label": "Cookie", "secret": True,
             "placeholder": "已登录 lite.trae.cn 时任一 /api/ 请求的 Cookie 请求头；留空则用已保存的凭证重检"}],
            "hint": "Cookie 只经 Persona 加密保存，插件不会写入磁盘或日志。只读同步：不会代发消息或代为确认。"}
        if self.origin.startswith("https://"):
            out["link"], out["link_text"] = self.origin + "/", "打开 TRAE Lite"
        if error:
            out["error"] = error
        return out

    def _account_prompt(self, error=""):
        out = {"step": "account", "fields": [
            {"name": "account", "label": "账号备注",
             "placeholder": "用于区分多个 TRAE 账号，例如“工作号”（最长 40 字）"}],
            "hint": "这个 Cookie 和账户信息里没有可用的稳定 UID。请填写一个本地备注；待确认的 Cookie 只在内存保留 5 分钟。"}
        if self.origin.startswith("https://"):
            out["link"], out["link_text"] = self.origin + "/", "打开 TRAE Lite"
        if error:
            out["error"] = error
        return out

    def _qr_prompt(self, qr, error=""):
        hint = "用 TRAE App 扫码，并在手机上确认登录。二维码只保存在本进程内存中。"
        if qr.get("scanned"):
            hint = "已扫码，请在手机上确认；确认成功后会自动完成登录。"
        out = {"step": "scan", "kind": "qr", "url": qr.get("url") or "", "interval": 2, "hint": hint}
        if error:
            out["error"] = error
        return out

    def _login_space(self):
        return self.config["organization_id"] or "personal"

    def _saved_cookie_for_qr(self):
        with self._lock:
            if self.session and self.session.get("cookie"):
                return self.session["cookie"]
        try:
            saved = self._load_secret()
        except Exception:
            saved = None
        return saved.get("cookie", "") if isinstance(saved, dict) else ""

    def login_step(self, p):
        if self.config_error:
            return {"step": "", "error": "请先在扩展设置里填写 base_url（%s）。" % self.config_error}
        with self._login_lock:
            step = p.get("step") or ""
            values = p.get("values") if isinstance(p.get("values"), dict) else {}
            if step == "account":
                return self._login_account(values)
            if step == "scan":
                return self._qr_poll_step()
            if step not in ("", "cookie"):
                return self._prompt()
            if step == "":
                self._qr = None
                self._pending_login = None
                if self.config["login_method"] == "cookie":
                    return self._prompt()
                return self._qr_start()
            return self._login_cookie(values)

    def _qr_start(self, error="", reused=None, expired=0):
        if reused is not None:
            client = reused
        else:
            try:
                client = self._client(self._saved_cookie_for_qr())
            except ValueError as e:
                return self._prompt(str(e))
        try:
            info = passport_login.start_qr(client, self.origin + "/")
        except passport_login.QRUnavailable:
            self._qr = None
            fallback = ("二维码已过期且无法自动刷新，请改用 Cookie。" if reused is not None
                        else "扫码登录当前不可用，请直接粘贴浏览器里的 Cookie。")
            return self._prompt(fallback)
        except UpstreamError as e:
            self._qr = None
            text = (self._login_error_text(e, qr=True) if reused is None
                    else "二维码刷新失败，请改用 Cookie。")
            return self._prompt(text)
        except Exception as e:
            self._log("starting QR login failed: %s" % type(e).__name__)
            self._qr = None
            return self._prompt("暂时无法获取二维码，请直接使用 Cookie。")
        self._qr = {"client": client, "token": info["token"], "url": info["url"], "expired": expired,
                    "network_since": 0, "scanned": False}
        return self._qr_prompt(self._qr, error)

    def _qr_poll_step(self):
        qr = self._qr
        if not qr:
            return self._prompt("二维码登录状态已失效，请重新开始登录或直接使用 Cookie。")
        try:
            result = passport_login.poll_qr(qr["client"], qr["token"], self.origin + "/")
        except UpstreamError as e:
            if e.kind == "offline":
                now = self.clock()
                qr["network_since"] = qr.get("network_since") or now
                if now - qr["network_since"] >= 30000:
                    self._qr = None
                    return self._prompt("二维码网络连接持续失败，请直接使用 Cookie。")
                return self._qr_prompt(qr, "网络暂时不通，保留原二维码并继续重试。")
            self._qr = None
            return self._prompt(self._login_error_text(e, qr=True))
        except passport_login.QRUnavailable:
            self._qr = None
            return self._prompt("扫码状态暂时无法确认，请直接使用 Cookie。")
        qr["network_since"] = 0
        state = result["state"]
        if state == passport_login.STATUS_NEW:
            qr["scanned"] = False
            return self._qr_prompt(qr)
        if state == passport_login.STATUS_SCANNED:
            qr["scanned"] = True
            return self._qr_prompt(qr)
        if state == passport_login.STATUS_EXPIRED:
            qr["expired"] += 1
            if qr["expired"] >= 2:
                self._qr = None
                return self._prompt("二维码已过期，请重新开始登录或直接使用 Cookie。")
            return self._qr_start("二维码已刷新，请重新扫码。", reused=qr["client"], expired=qr["expired"])
        if state == passport_login.STATUS_UNKNOWN:
            self._qr = None
            return self._prompt("无法识别扫码状态，请改用 Cookie 登录。")
        return self._qr_confirmed(qr, result)

    def _qr_confirmed(self, qr, result):
        client = qr["client"]
        location = result.get("redirect_url") or ""
        if location:
            if not passport_login.same_origin(location, self.origin):
                self._qr = None
                return self._prompt("确认后的跳转不在当前站点，已阻止把登录 Cookie 带到其他地址；请改用 Cookie 登录。")
            try:
                followed = passport_login.follow_redirect(client, self.origin, location)
            except UpstreamError as e:
                self._qr = None
                return self._prompt(self._login_error_text(e, qr=True))
            if not followed:
                self._qr = None
                return self._prompt("确认后的跳转超出当前站点，已停止跟随；请改用 Cookie 登录。")
        cookie = client.cookie_header()
        if not cookie:
            self._qr = None
            return self._prompt("扫码已确认，但没有拿到会话 Cookie；请改用浏览器 Cookie 登录。")
        self._qr = None
        return self._verify_and_finish(cookie, "qr", client=client)

    def _login_cookie(self, values):
        raw = values.get("cookie") or ""
        label = norm.one_line(values.get("account") or "", 40)
        preserve_id, account_name, method, saved = "", "", "cookie", None
        if raw.strip():
            try:
                cookie = parse_cookie(raw)
            except ValueError as e:
                return self._prompt(str(e))
        else:
            saved = dict(self.session) if self.session else None
            if not saved:
                try:
                    saved = self._load_secret()
                except Exception:
                    saved = None
            if not saved or not saved.get("cookie"):
                return self._prompt("还没有保存的凭证，请粘贴 Cookie。")
            cookie = saved["cookie"]
            preserve_id = saved.get("account_id") or ""
            account_name = saved.get("account_name") or ""
            method = saved.get("login_method") or "cookie"
        return self._verify_and_finish(cookie, method, label=label, account_id=preserve_id,
                                       account_name=account_name)

    def _login_account(self, values):
        pending = self._pending_login
        if not pending or pending.get("expires_at", 0) < self.clock():
            self._pending_login = None
            return self._prompt("待确认的 Cookie 已过期，请重新粘贴 Cookie。")
        label = norm.one_line(values.get("account") or "", 40)
        if not label:
            return self._account_prompt("请填写账号备注。")
        account_id = passport_login.account_id(self._login_space(), pending.get("uid", ""), label)
        saved = {"v": SECRET_VERSION, "cookie": pending["cookie"], "account_id": account_id,
                 "account_name": label, "login_method": pending.get("login_method", "cookie"),
                 "saved_at": self.clock()}
        self._pending_login = None
        return self._complete_login(saved)

    def _verify_and_finish(self, cookie, method, label="", client=None, account_id="", account_name=""):
        own = client is None
        if own:
            try:
                client = self._client(cookie)
            except ValueError as e:
                return self._prompt(str(e))
        info_name = ""
        try:
            if not account_id:
                uid = ""
                try:
                    uid, info_name = passport_login.account_info(client)
                except UpstreamError as e:
                    if e.kind in ("auth", "challenge", "forbidden"):
                        raise
                    # The account endpoint is only for a stable identity. Offline/changed/api there does not hide a
                    # valid business session; list_v35 remains the final login probe.
                if not uid:
                    uid = passport_login.uid_from_cookie(client.cookie_header())
            client.probe()
        except UpstreamError as e:
            if self.syncer is not None and e.kind in ("auth", "challenge", "forbidden", "rate_limited"):
                self.syncer.circuit.trip(e)
            return self._prompt(self._login_error_text(e))
        cookie = client.cookie_header() or cookie
        if not account_id:
            if not uid and not label:
                self._pending_login = {"cookie": cookie, "uid": "", "login_method": method,
                                       "expires_at": self.clock() + PENDING_LOGIN_MS}
                return self._account_prompt()
            account_id = passport_login.account_id(self._login_space(), uid, label)
        if not account_id:
            return self._account_prompt("无法生成稳定的账号标识，请填写账号备注。")
        name = label or account_name or info_name or "TRAE Lite"
        saved = {"v": SECRET_VERSION, "cookie": cookie, "account_id": account_id,
                 "account_name": norm.one_line(name, 40) or "TRAE Lite", "login_method": method,
                 "saved_at": self.clock()}
        return self._complete_login(saved)

    def _complete_login(self, saved):
        self._save_secret(saved)
        self._begin(saved)
        self.syncer.circuit.ok()
        self.ever_ok = True
        self._qr = None
        self._pending_login = None
        self.scheduler.wake()
        self.hub.emit("connector.changed", {"contribution": ID, "scope": "inbox"})
        return {"step": "cookie", "done": True, "account": saved["account_name"]}

    def _login_error_text(self, e, qr=False):
        if isinstance(e, UpstreamError):
            return {
                "auth": "Cookie 无效或登录已过期：请在浏览器重新登录后复制新的 Cookie。",
                "challenge": "TRAE 要求安全验证：请在浏览器完成验证后，回到这里粘贴新的 Cookie；插件不会尝试绕过验证。",
                "forbidden": "TRAE 拒绝了这个账号（403）：检查账号权限或 organization_id 配置。",
                "rate_limited": "TRAE 限流，请稍后再试。",
                "offline": "暂时连不上 TRAE，请检查网络后重试。",
            }.get(e.kind, "暂时无法确认登录（%s），请稍后重试。" % e.kind)
        return "暂时无法确认登录，请稍后重试。"

    def _identity(self, cookie, label, uid=""):
        """Compatibility wrapper for the original cookie-only identity helper."""
        return passport_login.account_id(self._login_space(), uid or passport_login.uid_from_cookie(cookie), label)

    def logout(self, p):
        with self._login_lock:
            self.scheduler.clear_hints()
            if self.frontier is not None:
                self.frontier.shutdown()
                self.frontier = None
            self._qr = None
            self._pending_login = None
            with self._secret_lock:
                with self._lock:
                    self.session = None
                    self.syncer = None
                self.hub.call(SECRETS + "delete", {"contribution": ID})
        return {}
