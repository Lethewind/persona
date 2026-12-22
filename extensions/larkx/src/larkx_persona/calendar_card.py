"""Readable summaries for the pinned LarkAgentX GENERAL_CALENDAR message."""
from datetime import datetime, timedelta, timezone
from zoneinfo import ZoneInfo

PLACEHOLDER = "[GENERAL_CALENDAR类型消息]"
FALLBACK = "[日程] 请在飞书中查看详情"


def _time_range(event):
    if event.startTime <= 0:
        return ""
    try:
        zone = ZoneInfo(event.startTimezone) if event.startTimezone else timezone.utc
    except (KeyError, ValueError):
        zone = timezone.utc

    def local(stamp):
        return datetime.fromtimestamp(stamp / 1000 if stamp >= 10**12 else stamp, zone)

    try:
        start = local(event.startTime)
        end = local(event.endTime) if event.endTime > 0 else None
    except (OverflowError, OSError, ValueError):
        return ""
    if event.isAllDay:
        dates = start.date().isoformat()
        if end and end.date() > start.date() + timedelta(days=1):
            dates += " 至 " + (end.date() - timedelta(days=1)).isoformat()
        return dates + " 全天"
    times = start.strftime("%Y-%m-%d %H:%M")
    if end and end > start:
        times += "–" + end.strftime("%H:%M" if start.date() == end.date() else "%Y-%m-%d %H:%M")
    return times + " " + str(zone)


def _summary(content):
    info = content.rsvpCardInfo
    event = info.basicEventInfo if info.HasField("basicEventInfo") else content.eventCard
    labels = {content.TRANSFER_CALENDAR_EVENT: "日程转让", content.RSVP_COMMENT: "日程回复",
              content.SWITCH_CALENDAR: "日历变更", content.APPOINTMENT_MESSAGE_NOTIFY: "预约通知",
              content.APPOINTMENT_MESSAGE_ROUND_ROBIN: "预约通知"}
    label = labels.get(content.calendarType, "日程")
    if info.cardStatus == info.UPDATED:
        label = "日程已更新"
    elif info.cardStatus == info.INVALID:
        label = "日程卡片已失效"
    title = " ".join(event.summary.split())
    lines = ["[%s] %s" % (label, title or "请在飞书中查看详情")]
    if info.cardStatus != info.INVALID:
        when = _time_range(event)
        places = dict.fromkeys(" ".join(p.split()) for p in [event.location, *event.meetingRooms] if p.strip())
        if when:
            lines.append(when)
        if places:
            lines.append("、".join(places))
    return "\n".join(lines)


def install():
    # The pinned client discards the bytes before calling listeners. Both push
    # and history look up this same decoder in the plugin's private process.
    from larkx.proto import decoders, lark_all_pb2
    from google.protobuf.message import DecodeError

    original = decoders.decode_message_content
    if getattr(original, "_calendar_card", False):
        return

    def decode(message_type, content_bytes):
        if message_type != 18:
            return original(message_type, content_bytes)
        try:
            card = lark_all_pb2.entities.GeneralCalendarContent.FromString(content_bytes)
            return _summary(card), None
        except (DecodeError, TypeError, ValueError):
            return FALLBACK, None

    decode._calendar_card = True
    decoders.decode_message_content = decode
