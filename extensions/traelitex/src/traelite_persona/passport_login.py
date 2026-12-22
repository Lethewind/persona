"""Passport QR sign-in helpers: start, poll, confirmation redirect and account identity.

The exact QR response fields and state enum were not proven by the public static bundle. Parsing therefore stays
deliberately narrow: raw status strings are mapped here, unknown values never mean success, and an endpoint that only
offers a QR image is treated as unavailable so the connector can fall back to a pasted cookie. No token, cookie or UID
is included in an exception or a log line.
"""
import hashlib
from urllib.parse import urljoin, urlsplit

from .trae_http import UpstreamError, cookie_value

QR_START_PATH = "/passport/web/get_qrcode/"
QR_POLL_PATH = "/passport/web/check_qrconnect/"
ACCOUNT_INFO_PATH = "/passport/account/info/v2/"
QR_NEXT = "/"
COMMON_QUERY = {
    "passport_jssdk_version": "5.1.4",
    "passport_jssdk_type": "lite",
    "is_from_ttaccountsdk": "1",
    "aid": "751148",
    "language": "zh-CN",
}
STATUS_NEW = "new"
STATUS_SCANNED = "scanned"
STATUS_CONFIRMED = "confirmed"
STATUS_EXPIRED = "expired"
STATUS_UNKNOWN = "unknown"
_KNOWN_STATES = {STATUS_NEW, STATUS_SCANNED, STATUS_CONFIRMED, STATUS_EXPIRED}
_MAX_TOKEN = 512
_MAX_CONTENT = 4096
_MAX_REDIRECT = 4096
_IMAGE_SUFFIXES = (".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".bmp", ".ico")


class QRUnavailable(Exception):
    """QR cannot be used (404, unsupported business code, no token or no encodable content). The connector shows the
    cookie form immediately; the reason is a short public-safe token, never the upstream body."""

    def __init__(self, reason="unavailable"):
        super().__init__(reason)
        self.reason = reason


def _containers(doc):
    """The top-level object and its data/qrcode objects, without recursively accepting an unrelated `url`."""
    if not isinstance(doc, dict):
        return []
    out = [doc]
    data = doc.get("data")
    if isinstance(data, dict):
        out.append(data)
        for key in ("qrcode", "qr_code", "qr", "data", "user", "user_info"):
            nested = data.get(key)
            if isinstance(nested, dict):
                out.append(nested)
    return out


def _first(doc, keys):
    for container in _containers(doc):
        for key in keys:
            value = container.get(key)
            if isinstance(value, (str, int, float)) and not isinstance(value, bool) and value not in (None, ""):
                return value
    return ""


def _safe_text(value, most):
    if isinstance(value, (int, float)) and not isinstance(value, bool):
        value = str(value)
    if not isinstance(value, str):
        return ""
    value = value.strip()
    if not value or len(value) > most:
        return ""
    if any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in value):
        return ""
    return value


def parse_qr_start(doc):
    """(token, qr_content) from a get_qrcode answer; ("", "") when either is unusable. Image-only fields are ignored:
    the standard library cannot turn an image URL or a data-URI picture back into the QR payload."""
    token = _safe_text(_first(doc, ("token", "qrcode_token", "qr_token", "qrcode_index_token")), _MAX_TOKEN)
    content = _safe_text(_first(doc, (
        "qrcode_content", "qr_content", "qrcode_text", "qr_text", "qrcode", "qr_code", "content")), _MAX_CONTENT)
    if not content:
        # Some answers put the scan target under `url` inside the qrcode object; a top-level/redirect URL is not it.
        for container in _containers(doc)[2:]:
            content = _safe_text(container.get("url"), _MAX_CONTENT)
            if content:
                break
    if not token or not content or _is_image(content):
        return "", ""
    return token, content


def _is_image(value):
    low = value.lower()
    if low.startswith("data:image/"):
        return True
    try:
        path = urlsplit(value).path.lower()
    except ValueError:
        return True
    return path.endswith(_IMAGE_SUFFIXES)


def parse_qr_poll(doc):
    """One of new/scanned/confirmed/expired/unknown. Any other raw value is unknown and therefore never a success."""
    raw = _first(doc, ("status", "state", "qr_status", "scan_status", "status_text"))
    if not isinstance(raw, str):
        return STATUS_UNKNOWN
    raw = raw.strip().lower()
    return raw if raw in _KNOWN_STATES else STATUS_UNKNOWN


def poll_redirect(doc):
    value = _safe_text(_first(doc, ("redirect_url", "redirect_uri", "redirectUrl")), _MAX_REDIRECT)
    return value


def start_qr(client, next_url=QR_NEXT):
    """GET get_qrcode once and parse it. HTTP errors other than 429/challenge/5xx mean 'not enabled' to the connector."""
    reply = client.passport_get(QR_START_PATH, query=dict(COMMON_QUERY, **{"next": next_url}))
    if reply.status != 200:
        raise QRUnavailable("http_%d" % reply.status)
    doc = reply.json()
    code = _code(doc)
    if code not in (0, None):
        raise QRUnavailable("business_code")
    token, content = parse_qr_start(doc)
    if not token or not content:
        raise QRUnavailable("missing_qr")
    return {"token": token, "url": content}


def poll_qr(client, token, next_url=QR_NEXT):
    """GET check_qrconnect once for the same token. The token is query data and must not appear in logs."""
    if not token:
        raise QRUnavailable("missing_token")
    reply = client.passport_get(QR_POLL_PATH, query=dict(COMMON_QUERY, **{"next": next_url, "token": token}))
    if 300 <= reply.status < 400:
        # Some deployments confirm by redirecting instead of returning a JSON state. The Location is still validated
        # as same-origin by the connector before it is followed.
        return {"state": STATUS_CONFIRMED, "redirect_url": reply.location(), "reply": reply}
    if reply.status != 200:
        raise QRUnavailable("poll_http_%d" % reply.status)
    doc = reply.json()
    return {"state": parse_qr_poll(doc), "redirect_url": poll_redirect(doc), "reply": reply}


def _code(doc):
    if not isinstance(doc, dict) or "code" not in doc:
        return None
    try:
        return int(doc.get("code"))
    except (TypeError, ValueError):
        return "unknown"


def _effective_port(parts):
    try:
        return parts.port or (443 if parts.scheme == "https" else 80)
    except ValueError:
        return -1


def same_origin(location, origin):
    """Whether location stays on the configured web origin. Production origin is https (normalizer rejects plain
    http except loopback), so an http downgrade or a different host/port is rejected here as well."""
    if not isinstance(location, str) or not location.strip() or len(location) > _MAX_REDIRECT:
        return False
    try:
        target = urlsplit(urljoin(origin + "/", location.strip()))
        base = urlsplit(origin)
    except ValueError:
        return False
    if target.scheme not in ("http", "https") or target.username or target.password:
        return False
    return (target.scheme == base.scheme and (target.hostname or "").lower() == (base.hostname or "").lower()
            and _effective_port(target) == _effective_port(base))


def follow_redirect(client, origin, location, max_hops=3):
    """Follows only same-origin 3xx/redirect_url hops, carrying the login client's cookie jar. Returns False before
    sending a cross-origin request. Cookies set along the way are merged by Client.passport_get."""
    if not location:
        return True
    url = urljoin(origin + "/", location)
    for _ in range(max_hops + 1):
        if not same_origin(url, origin):
            return False
        parts = urlsplit(url)
        path = parts.path or "/"
        if parts.query:
            path += "?" + parts.query
        reply = client.passport_get(path)
        if 300 <= reply.status < 400 and reply.location():
            url = urljoin(url, reply.location())
            continue
        return True
    return False


def account_info(client):
    """(stable_uid, display_name) from GET /passport/account/info/v2/. Missing fields are empty strings; the caller
    decides whether uid_tt or the user's label is enough. Raw UID is returned for hashing only."""
    data = client.get(ACCOUNT_INFO_PATH)
    uid = ""
    for container in _containers(data):
        for key in ("user_id_str", "user_id", "uid_str", "uid"):
            value = container.get(key)
            if isinstance(value, (int, str)) and not isinstance(value, bool):
                uid = _safe_text(value, 128)
                if uid:
                    break
        if uid:
            break
    name = ""
    for container in _containers(data):
        for key in ("screen_name", "nickname", "name"):
            name = _safe_text(container.get(key), 80)
            if name:
                break
        if name:
            break
    return uid, name


def uid_from_cookie(cookie):
    return cookie_value(cookie or "", "uid_tt")


def account_id(space, uid, label=""):
    """The same id for QR and cookie sign-in: a hash of the stable account UID first, then uid_tt (passed as uid by
    the caller), and only then the user's label. The raw uid never reaches SQLite or the secret."""
    if uid:
        who = "uid:" + hashlib.sha256(uid.encode("utf-8")).hexdigest()[:16]
    elif label:
        who = "label:" + label
    else:
        return ""
    return "%s|%s" % (space or "personal", who)


def safe_error_kind(error):
    """A public-safe classification for login prompts; UpstreamError already carries only path/status/code."""
    if isinstance(error, UpstreamError):
        return error.kind
    return "offline"
