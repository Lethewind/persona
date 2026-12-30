"""Offline tests for the long-connection WebSocket receiver in real.py: frame decoding, command dispatch,
rate-limited sanitized warnings, connection cleanup, and an end-to-end trusted-sender /ai trigger.

They use only the standard library. A small pure-Python protobuf wire codec stands in for LarkAgentX's generated
classes, and the real protobuf wire format is covered separately by test_real.py's RealTest.
"""
import asyncio
import contextlib
import gzip
import io
import os
import sys
import tempfile
import threading
import time
import types
import unittest
import zlib
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_agent import ChannelHub  # noqa: E402
from test_connector import Backend  # noqa: E402

from larkx_persona import real  # noqa: E402
from larkx_persona.agent_trusted import normalize_agent_trusted_rules  # noqa: E402
from larkx_persona.connector import Connector  # noqa: E402
from larkx_persona.real import RealBackend  # noqa: E402
from larkx_persona.store import Store  # noqa: E402

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
TRUSTED = "u_trusted_1"
OWNER = "7001"
GROUP_CHAT = "c_group_1"


class FakeAuthExpired(Exception):
    pass


# --- Minimal protobuf wire codec for offline tests -------------------------------------------------------------

def _varint(value):
    value = int(value)
    if value < 0:
        value &= (1 << 64) - 1
    out = bytearray()
    while True:
        byte = value & 0x7F
        value >>= 7
        if value:
            out.append(byte | 0x80)
        else:
            out.append(byte)
            return bytes(out)


def _read_varint(data, index):
    shift = value = 0
    while index < len(data) and shift < 70:
        byte = data[index]
        index += 1
        value |= (byte & 0x7F) << shift
        if not byte & 0x80:
            return value, index
        shift += 7
    raise ValueError("bad varint")


def _parse_wire(data):
    fields, index = [], 0
    data = bytes(data)
    while index < len(data):
        key, index = _read_varint(data, index)
        number, wire = key >> 3, key & 7
        if wire == 0:
            value, index = _read_varint(data, index)
        elif wire == 2:
            size, index = _read_varint(data, index)
            if index + size > len(data):
                raise ValueError("truncated field")
            value = data[index:index + size]
            index += size
        elif wire == 1:
            if index + 8 > len(data):
                raise ValueError("truncated fixed64")
            value = data[index:index + 8]
            index += 8
        elif wire == 5:
            if index + 4 > len(data):
                raise ValueError("truncated fixed32")
            value = data[index:index + 4]
            index += 4
        else:
            raise ValueError("unsupported wire type")
        fields.append((number, wire, value))
    return fields


def _field_varint(number, value):
    return _varint((number << 3) | 0) + _varint(value)


def _field_bytes(number, value):
    if isinstance(value, str):
        value = value.encode("utf-8")
    value = bytes(value)
    return _varint((number << 3) | 2) + _varint(len(value)) + value


class FakeMessage:
    STRINGS = {1: "id", 3: "fromId", 8: "rootId", 9: "parentId", 10: "chatId", 12: "cid", 20: "threadId",
               24: "channelId"}
    INTS = {2: "type", 4: "createTime", 7: "fromType", 13: "position", 46: "chatType", 62: "createTimeMs"}
    BOOLS = {23: "isRemoved", 41: "isNoTraceRemoved", 53: "isBatchCopyMessages"}

    def __init__(self):
        self.id = ""
        self.type = 0
        self.fromId = ""
        self.createTime = 0
        self.content = b""
        self.fromType = 0
        self.rootId = ""
        self.parentId = ""
        self.chatId = ""
        self.cid = ""
        self.position = 0
        self.threadId = ""
        self.channelId = ""
        self.isRemoved = False
        self.isNoTraceRemoved = False
        self.chatType = 0
        self.createTimeMs = 0
        self.atOutChatterIds = []
        self.atUserIdList = []
        self.isDeleted = False

    def ParseFromString(self, raw):
        for number, wire, value in _parse_wire(raw):
            if wire == 2 and number in self.STRINGS:
                setattr(self, self.STRINGS[number], value.decode("utf-8", "replace"))
            elif wire == 0 and number in self.INTS:
                setattr(self, self.INTS[number], int(value))
            elif wire == 0 and number in self.BOOLS:
                setattr(self, self.BOOLS[number], bool(value))
            elif wire == 2 and number == 5:
                self.content = bytes(value)
            elif wire == 2 and number == 38:
                self.atOutChatterIds.append(value.decode("utf-8", "replace"))
            elif wire == 0 and number == 64:
                self.atUserIdList.append(int(value))


class FakeFrame:
    def __init__(self):
        self.payloadEncoding = ""
        self.payloadType = ""
        self.payload = b""

    def ParseFromString(self, raw):
        for number, wire, value in _parse_wire(raw):
            if wire == 2 and number == 6:
                self.payloadEncoding = value.decode("utf-8", "replace")
            elif wire == 2 and number == 7:
                self.payloadType = value.decode("utf-8", "replace")
            elif wire == 2 and number == 8:
                self.payload = bytes(value)


class FakePacket:
    def __init__(self):
        self.sid = ""
        self.cmd = 0
        self.payload = b""

    def ParseFromString(self, raw):
        for number, wire, value in _parse_wire(raw):
            if wire == 2 and number == 1:
                self.sid = value.decode("utf-8", "replace")
            elif wire == 0 and number == 3:
                self.cmd = int(value)
            elif wire == 2 and number == 5:
                self.payload = bytes(value)


class FakePushMessagesRequest:
    def __init__(self):
        self.messages = {}
        self.messagesAtMe = {}

    def ParseFromString(self, raw):
        for number, wire, value in _parse_wire(raw):
            if wire != 2:
                continue
            if number == 1:
                key, body = "", b""
                for sub_number, sub_wire, sub_value in _parse_wire(value):
                    if sub_wire == 2 and sub_number == 1:
                        key = sub_value.decode("utf-8", "replace")
                    elif sub_wire == 2 and sub_number == 2:
                        body = sub_value
                message = FakeMessage()
                message.ParseFromString(body)
                self.messages[key] = message
            elif number == 9:
                key, flag = "", False
                for sub_number, sub_wire, sub_value in _parse_wire(value):
                    if sub_wire == 2 and sub_number == 1:
                        key = sub_value.decode("utf-8", "replace")
                    elif sub_wire == 0 and sub_number == 2:
                        flag = bool(sub_value)
                self.messagesAtMe[key] = flag


class FakeImprotoPacket:
    def __init__(self):
        self.sid = ""
        self.cmd = 0
        self.payload = b""
        self.compactedSids = []

    def ParseFromString(self, raw):
        for number, wire, value in _parse_wire(raw):
            if wire == 2 and number == 1:
                self.sid = value.decode("utf-8", "replace")
            elif wire == 0 and number == 3:
                self.cmd = int(value)
            elif wire == 2 and number == 5:
                self.payload = bytes(value)
            elif wire == 0 and number == 13:
                self.compactedSids.append(int(value))


class FakeBatchCopyMessages:
    def __init__(self):
        self.messageIds = []
        self.lastMessage = None
        self._has_last = False

    def HasField(self, name):
        return name == "lastMessage" and self._has_last

    def ParseFromString(self, raw):
        for number, wire, value in _parse_wire(raw):
            if wire == 0 and number == 1:
                self.messageIds.append(int(value))
            elif wire == 2 and number == 3:
                message = FakeMessage()
                message.ParseFromString(value)
                self.lastMessage = message
                self._has_last = True


MSG_TYPE_NAMES = {
    0: "UNKNOWN", 2: "POST", 3: "FILE", 4: "TEXT", 5: "IMAGE", 6: "SYSTEM", 7: "AUDIO", 8: "EMAIL",
    9: "SHARE_GROUP_CHAT", 10: "STICKER", 11: "MERGE_FORWARD", 12: "CALENDAR", 13: "CLOUD_FILE", 14: "CARD",
    15: "MEDIA", 16: "SHARE_CALENDAR_EVENT", 17: "HONGBAO", 18: "GENERAL_CALENDAR", 19: "VIDEO_CHAT",
    20: "LOCATION", 22: "COMMERCIALIZED_HONGBAO", 23: "SHARE_USER_CARD", 24: "TODO", 25: "FOLDER",
}


def _enum_to_int(value):
    if isinstance(value, bool):
        return 0
    if isinstance(value, int):
        return value
    if isinstance(value, str):
        for number, name in MSG_TYPE_NAMES.items():
            if value == name:
                return number
        try:
            return int(value)
        except ValueError:
            return 0
    return 0


def _resolve_scope(msg_id, msg_type, chat_type, root_id, thread_id, thread_chat=False):
    if chat_type == 1:
        return ("chat", "")
    if root_id and root_id != "0":
        return ("topic", thread_id or root_id)
    if (thread_chat or chat_type == 3) and msg_type != 6:
        return ("topic", msg_id or "")
    return ("chat", "")


def _parse_rich_element(raw):
    tag, prop, children = 0, b"", []
    for number, wire, value in _parse_wire(raw):
        if wire == 0 and number == 1:
            tag = int(value)
        elif wire == 2 and number == 3:
            prop = bytes(value)
        elif wire == 2 and number == 4:
            children.append(value.decode("utf-8", "replace"))
    return {"tag": tag, "property": prop, "childIds": children}


def _parse_rich_elements(raw):
    dictionary = {}
    for number, wire, value in _parse_wire(raw):
        if wire == 2 and number == 1:
            key, body = "", b""
            for sub_number, sub_wire, sub_value in _parse_wire(value):
                if sub_wire == 2 and sub_number == 1:
                    key = sub_value.decode("utf-8", "replace")
                elif sub_wire == 2 and sub_number == 2:
                    body = sub_value
            dictionary[key] = _parse_rich_element(body)
    return {"dictionary": dictionary}


def _parse_rich_text(raw):
    element_ids, inner, elements = [], "", None
    for number, wire, value in _parse_wire(raw):
        if wire == 2 and number == 1:
            element_ids.append(value.decode("utf-8", "replace"))
        elif wire == 2 and number == 2:
            inner = value.decode("utf-8", "replace")
        elif wire == 2 and number == 3:
            elements = _parse_rich_elements(value)
    return {"elementIds": element_ids, "innerText": inner, "elements": elements or {"dictionary": {}}}


def _decode_message_content(message_type, content):
    if message_type == 4:
        text, rich = "", None
        for number, wire, value in _parse_wire(content or b""):
            if wire == 2 and number == 1:
                text = value.decode("utf-8", "replace")
            elif wire == 2 and number == 3:
                rich = _parse_rich_text(value)
        data = {"text": text}
        if rich is not None:
            data["richText"] = rich
        return text, data
    if message_type == 2:
        title, text, rich = "", "", None
        for number, wire, value in _parse_wire(content or b""):
            if wire == 2 and number == 1:
                title = value.decode("utf-8", "replace")
            elif wire == 2 and number == 2:
                text = value.decode("utf-8", "replace")
            elif wire == 2 and number == 6:
                rich = _parse_rich_text(value)
        data = {"title": title, "text": text}
        if rich is not None:
            data["richText"] = rich
        return ("[富文本] %s\n%s" % (title, text)).strip(), data
    return ("", None)


def _fake_modules(websockets=None):
    proto_pb2 = types.ModuleType("larkx.proto.proto_pb2")
    proto_pb2.Frame = FakeFrame
    proto_pb2.Packet = FakePacket
    proto_pb2.entities = types.SimpleNamespace(Message=FakeMessage)

    lark_all_pb2 = types.ModuleType("larkx.proto.lark_all_pb2")
    lark_all_pb2.improto = types.SimpleNamespace(Packet=FakeImprotoPacket)
    lark_all_pb2.messages = types.SimpleNamespace(
        PushMessagesRequest=FakePushMessagesRequest,
        PushBatchCopyMessages=FakeBatchCopyMessages,
    )
    lark_all_pb2.entities = types.SimpleNamespace(Message=FakeMessage)

    decoders = types.ModuleType("larkx.proto.decoders")
    decoders.MSG_TYPE_NAMES = MSG_TYPE_NAMES
    decoders.enum_to_int = _enum_to_int
    decoders.resolve_scope = _resolve_scope
    decoders.decode_message_content = _decode_message_content

    larkx = types.ModuleType("larkx")
    larkx.__path__ = []
    proto = types.ModuleType("larkx.proto")
    proto.__path__ = []
    proto.proto_pb2 = proto_pb2
    proto.lark_all_pb2 = lark_all_pb2
    proto.decoders = decoders
    larkx.proto = proto

    modules = {
        "larkx": larkx,
        "larkx.proto": proto,
        "larkx.proto.proto_pb2": proto_pb2,
        "larkx.proto.lark_all_pb2": lark_all_pb2,
        "larkx.proto.decoders": decoders,
    }
    if websockets is not None:
        modules["websockets"] = websockets
    return modules, proto_pb2, lark_all_pb2


# --- Wire builders ---------------------------------------------------------------------------------------------

def _frame(payload, encoding=None, payload_type=None):
    out = b""
    if encoding is not None:
        out += _field_bytes(6, encoding)
    if payload_type is not None:
        out += _field_bytes(7, payload_type)
    return out + _field_bytes(8, payload)


def _packet(cmd, payload=b"", sid=None):
    out = b""
    if sid is not None:
        out += _field_bytes(1, sid)
    return out + _field_varint(3, cmd) + _field_bytes(5, payload)


def _text_content(text):
    return _field_bytes(1, text)


def _message_raw(msg_id="m1", *, msg_type=4, content=None, from_id=TRUSTED, from_type=1,
                 chat_id=GROUP_CHAT, channel_id=None, chat_type=2, position=1, create_time=None,
                 create_time_ms=None, root_id=None, parent_id=None, thread_id=None,
                 at_out=(), at_users=(), is_removed=False, is_no_trace_removed=False):
    if content is None:
        content = _text_content("hello")
    out = b""
    if msg_id is not None:
        out += _field_bytes(1, msg_id)
    if msg_type is not None:
        out += _field_varint(2, msg_type)
    if from_id is not None:
        out += _field_bytes(3, from_id)
    if create_time is not None:
        out += _field_varint(4, int(create_time))
    if content is not None:
        out += _field_bytes(5, content)
    if from_type is not None:
        out += _field_varint(7, from_type)
    if root_id:
        out += _field_bytes(8, root_id)
    if parent_id:
        out += _field_bytes(9, parent_id)
    if chat_id:
        out += _field_bytes(10, chat_id)
    if position is not None:
        out += _field_varint(13, int(position))
    if thread_id:
        out += _field_bytes(20, thread_id)
    if is_removed:
        out += _field_varint(23, 1)
    if channel_id:
        out += _field_bytes(24, channel_id)
    for item in at_out:
        out += _field_bytes(38, item)
    if is_no_trace_removed:
        out += _field_varint(41, 1)
    if chat_type is not None:
        out += _field_varint(46, chat_type)
    if create_time_ms is not None:
        out += _field_varint(62, int(create_time_ms))
    for item in at_users:
        out += _field_varint(64, int(item))
    return out


def _push_request(messages, at_me=()):
    out = b""
    for key, body in messages:
        out += _field_bytes(1, _field_bytes(1, key) + _field_bytes(2, body))
    for key in at_me:
        out += _field_bytes(9, _field_bytes(1, key) + _field_varint(2, 1))
    return out


def _batch_copy(message_ids, last_message=None):
    out = b"".join(_field_varint(1, int(item)) for item in message_ids)
    if last_message is not None:
        out += _field_bytes(3, last_message)
    return out


def _text_property(value):
    return _field_bytes(1, value)


def _rich_element(tag, prop=b"", children=()):
    out = _field_varint(1, tag)
    if prop:
        out += _field_bytes(3, prop)
    for child in children:
        out += _field_bytes(4, child)
    return out


def _rich_text(elements, order=None):
    order = list(order if order is not None else elements.keys())
    out = b"".join(_field_bytes(1, key) for key in order)
    dictionary = b"".join(
        _field_bytes(1, _field_bytes(1, key) + _field_bytes(2, elements[key])) for key in order)
    return out + _field_bytes(3, dictionary)


def _post_content(title, elements, order=None, text=""):
    out = _field_bytes(1, title)
    if text:
        out += _field_bytes(2, text)
    return out + _field_bytes(6, _rich_text(elements, order))


# --- Test doubles ----------------------------------------------------------------------------------------------

class FakeClient:
    def __init__(self, responses=None, thread_chats=None, order=None):
        self.acks = []
        self.calls = []
        self.thread_queries = []
        self.responses = dict(responses or {})
        self.thread_chats = dict(thread_chats or {})
        self.order = order if order is not None else []

    async def send_ack(self, ws, sid):
        self.acks.append(sid)
        self.order.append(("ack", sid))

    def api(self, name, payload):
        self.calls.append((name, payload))
        result = self.responses.get(name)
        if isinstance(result, Exception):
            raise result
        if callable(result):
            return result(payload)
        return result

    def is_thread_chat(self, chat):
        self.thread_queries.append(str(chat))
        return bool(self.thread_chats.get(chat, False))


def _backend():
    backend = RealBackend(ROOT, "", "test")
    backend._auth = types.SimpleNamespace(user_id=OWNER)
    backend._extract_key = lambda *_: ""
    backend._lark = types.SimpleNamespace(AuthExpired=FakeAuthExpired)
    return backend


class FramePayloadTest(unittest.TestCase):
    def test_plain_identity_pb_pass_through(self):
        payload = b"\x00plain frame"
        for encoding in (None, "", "identity", "pb", "IDENTITY"):
            with self.subTest(encoding=encoding):
                self.assertEqual(real._decode_frame_payload(payload, encoding), payload)

    def test_gzip_with_encoding_and_unlabeled_magic(self):
        payload = b"hello gzip" * 50
        packed = gzip.compress(payload)
        self.assertEqual(real._decode_frame_payload(packed, "gzip"), payload)
        self.assertEqual(real._decode_frame_payload(packed, "GZIP"), payload)
        self.assertEqual(real._decode_frame_payload(packed, ""), payload)
        self.assertEqual(real._decode_frame_payload(packed, None), payload)
        # identity/pb say the payload is not compressed even when it starts with the gzip magic.
        self.assertEqual(real._decode_frame_payload(packed, "identity"), packed)
        self.assertEqual(real._decode_frame_payload(packed, "pb"), packed)

    def test_deflate_and_zlib(self):
        payload = b"hello deflate" * 50
        packed = zlib.compress(payload)
        for encoding in ("deflate", "zlib", "ZLIB"):
            with self.subTest(encoding=encoding):
                self.assertEqual(real._decode_frame_payload(packed, encoding), payload)

    def test_json_is_skipped(self):
        self.assertIsNone(real._decode_frame_payload(b'{"cmd": 6}', "json"))
        self.assertIsNone(real._decode_frame_payload(gzip.compress(b"{}"), "JSON"))

    def test_json_payload_type_is_skipped(self):
        payload = b'{"type": "pong"}'
        for encoding in (None, "", "utf8", "UTF-8", "json", "br", "gzip"):
            for payload_type in ("json", " JSON ", "Json"):
                with self.subTest(encoding=encoding, payload_type=payload_type):
                    self.assertIsNone(real._decode_frame_payload(payload, encoding, payload_type=payload_type))
        self.assertEqual(real._decode_frame_payload(b"pb-bytes", "pb", payload_type="pb"), b"pb-bytes")
        self.assertEqual(real._decode_frame_payload(b"raw", "", payload_type=""), b"raw")

    def test_corrupt_compressed_data_raises(self):
        for encoding in ("gzip", "deflate", "zlib"):
            with self.subTest(encoding=encoding):
                with self.assertRaises(Exception):
                    real._decode_frame_payload(b"not compressed data", encoding)
        with self.assertRaises(Exception):
            real._decode_frame_payload(gzip.compress(b"hello")[:8], "gzip")

    def test_decompression_size_limit(self):
        for encoding, packed in (
            ("gzip", gzip.compress(b"A" * 5000)),
            ("", gzip.compress(b"A" * 5000)),
            ("zlib", zlib.compress(b"A" * 5000)),
        ):
            with self.subTest(encoding=encoding):
                with self.assertRaises(ValueError):
                    real._decode_frame_payload(packed, encoding, most=1024)
                self.assertEqual(real._decode_frame_payload(packed, encoding, most=5000), b"A" * 5000)

    def test_unknown_encoding_raises(self):
        for encoding in ("br", "snappy", "gzip2"):
            with self.subTest(encoding=encoding):
                with self.assertRaises(ValueError):
                    real._decode_frame_payload(b"anything", encoding)


class WsDispatchTest(unittest.TestCase):
    def setUp(self):
        self.modules, self.P, self.L = _fake_modules()
        self.backend = _backend()
        self.stderr = io.StringIO()

    def handle(self, raw, client=None, delivered=None, received=None, backend=None):
        client = client or FakeClient()
        backend = backend or self.backend
        if received is None:
            delivered = [] if delivered is None else delivered

            async def received(message):
                delivered.append(message)
        with mock.patch.dict(sys.modules, self.modules), contextlib.redirect_stderr(self.stderr):
            asyncio.run(backend._handle_ws_raw(raw, object(), client, received, self.P, self.L))
        return delivered

    def test_ack_is_sent_before_dispatch_and_json_skips_ack(self):
        events = []
        client = FakeClient(order=events)
        body = _push_request([("k1", _message_raw("m1", content=_text_content("hi"), create_time=1793000000))])
        good = _frame(gzip.compress(_packet(6, body, sid="s1")), "gzip")

        async def received(message):
            events.append(("message", message["id"]))

        with mock.patch.dict(sys.modules, self.modules), contextlib.redirect_stderr(self.stderr):
            asyncio.run(self.backend._handle_ws_raw(good, object(), client, received, self.P, self.L))
        self.assertEqual(client.acks, ["s1"])
        self.assertEqual(events, [("ack", "s1"), ("message", "m1")])

        client2 = FakeClient()
        skipped = _frame(b'{"sid": "s-json", "cmd": 6}', "json")
        delivered = self.handle(skipped, client=client2)
        self.assertEqual(client2.acks, [])
        self.assertEqual(delivered, [])
        self.assertEqual(self.stderr.getvalue(), "")

        client3 = FakeClient()
        delivered3 = self.handle(_frame(_packet(6, body)), client=client3)
        self.assertEqual(client3.acks, [])
        self.assertEqual([m["id"] for m in delivered3], ["m1"])

    def test_payload_type_json_skips_without_ack_warning_and_continues(self):
        delivered = []
        client = FakeClient()
        for encoding in ("utf8", "UTF-8", "", "br", None):
            with self.subTest(encoding=encoding):
                skipped = _frame(b'{"type": "pong", "sid": "no-ack"}', encoding, payload_type="json")
                self.handle(skipped, client=client, delivered=delivered)
        self.assertEqual(client.acks, [])
        self.assertEqual(delivered, [])
        self.assertEqual(self.stderr.getvalue(), "")
        body = _push_request([("k", _message_raw("m-after-json", content=_text_content("ok"), create_time=1793000000))])
        self.handle(_frame(_packet(6, body, sid="s-after")), client=client, delivered=delivered)
        self.assertEqual(client.acks, ["s-after"])
        self.assertEqual([m["id"] for m in delivered], ["m-after-json"])
        self.assertEqual(self.stderr.getvalue(), "")

    def test_topic_group_root_with_zero_root_id_queries_thread_chat(self):
        live = _message_raw("m_root", content=_text_content("topic root"), chat_id="c_thread", chat_type=2,
                            position=1, create_time=1793000000, root_id="0")
        client = FakeClient(thread_chats={"c_thread": True})
        delivered = self.handle(_frame(_packet(6, _push_request([("k", live)]))), client=client)
        self.assertEqual(client.thread_queries, ["c_thread"])
        self.assertEqual(len(delivered), 1)
        got = delivered[0]
        self.assertTrue(got["in_topic"])
        self.assertEqual((got["root"], got["topic_id"]), ("m_root", "m_root"))

        not_thread = FakeClient(thread_chats={"c_thread": False})
        delivered_plain = self.handle(_frame(_packet(6, _push_request([("k", live)]))), client=not_thread)
        self.assertEqual(not_thread.thread_queries, ["c_thread"])
        self.assertFalse(delivered_plain[0]["in_topic"])
        self.assertEqual(delivered_plain[0]["root"], "")

        hydrated = _message_raw("102", content=_text_content("hydrated root"), chat_id="c_thread", chat_type=2,
                                position=30, create_time=1793000010, root_id="0")
        response = {"messages": {
            "101": {"id": "101", "type": 4, "fromId": TRUSTED, "fromType": 1, "chatId": "c_thread", "chatType": 2,
                    "rootId": "0", "position": 10, "createTime": 1793000001, "content": _text_content("pulled root")},
        }}
        hydrated_client = FakeClient(responses={"messages.PullMessagesByIdsRequest": response},
                                     thread_chats={"c_thread": True})
        hydrated_delivered = self.handle(
            _frame(_packet(134, _batch_copy([101, 102], hydrated))), client=hydrated_client)
        self.assertEqual(hydrated_client.thread_queries, ["c_thread", "c_thread"])
        self.assertEqual([m["id"] for m in hydrated_delivered], ["101", "102"])
        for message in hydrated_delivered:
            self.assertTrue(message["in_topic"])
            self.assertEqual((message["root"], message["topic_id"]), (message["id"], message["id"]))
        self.assertEqual(self.stderr.getvalue(), "")

    def test_nonzero_root_id_skips_thread_chat_and_cleans_id_sentinels(self):
        reply = _message_raw("m_reply", content=_text_content("reply"), chat_id="c_group_1", chat_type=2,
                             position=-1, create_time=1793000000, root_id="r_real", thread_id="0")
        client = FakeClient(thread_chats={"c_group_1": True})
        delivered = self.handle(_frame(_packet(6, _push_request([("k", reply)]))), client=client)
        self.assertEqual(client.thread_queries, [])
        self.assertEqual(delivered[0]["root"], "r_real")
        self.assertEqual(delivered[0]["topic_id"], "r_real")

        for sentinel in (None, "", "0", 0, " 0 ", "   "):
            with self.subTest(sentinel=sentinel):
                querying = FakeClient(thread_chats={"c_group_1": True})
                value = {"chatType": 2, "type": 4, "chatId": "c_group_1", "rootId": sentinel}
                self.assertTrue(RealBackend._thread_chat_for(querying, value))
                self.assertEqual(querying.thread_queries, ["c_group_1"])
        for root in ("r_real", 123, "  r_real  "):
            with self.subTest(root=root):
                skipped = FakeClient(thread_chats={"c_group_1": True})
                value = {"chatType": 2, "type": 4, "chatId": "c_group_1", "rootId": root}
                self.assertFalse(RealBackend._thread_chat_for(skipped, value))
                self.assertEqual(skipped.thread_queries, [])

    def test_cmd6_preserves_metadata_and_topic_group_root(self):
        first = _message_raw(
            "m1", msg_type=4, content=_text_content("hello"), from_id="u_trusted_1", from_type=1,
            chat_id="c_group_1", chat_type=2, position=7, create_time=1793000000,
            at_out=["all"], is_removed=True, is_no_trace_removed=True,
        )
        second = _message_raw(
            "m2", msg_type=4, content=_text_content("thread root"), from_id="u_other", from_type=2,
            chat_id="c_thread", chat_type=2, position=8, create_time=123, create_time_ms=1793000002000,
            at_users=[int(OWNER)],
        )
        body = _push_request([("k1", first), ("k2", second)], at_me=["m1"])
        client = FakeClient(thread_chats={"c_thread": True})
        delivered = self.handle(_frame(_packet(6, body)), client=client)

        self.assertEqual([m["id"] for m in delivered], ["m1", "m2"])
        one, two = delivered
        self.assertEqual((one["sender"], one["sender_type"], one["position"]), ("u_trusted_1", "user", 7))
        self.assertTrue(one["at_me"])
        self.assertTrue(one["at_all"])
        self.assertTrue(one["recalled"])
        self.assertTrue(one["deleted"])
        self.assertAlmostEqual(one["at"], 1793000000.0)
        self.assertEqual((two["sender_type"], two["at_me"]), ("bot", True))
        self.assertAlmostEqual(two["at"], 1793000002.0)
        self.assertTrue(two["in_topic"])
        self.assertEqual((two["root"], two["topic_id"]), ("m2", "m2"))

    def test_cmd6000_dedupes_sids_and_dispatches_in_order(self):
        inner = _field_bytes(1, "2") + b"".join(
            _field_varint(13, value) for value in (3, 2, 1, 1))
        packets = {}
        for sid, msg_id in (("1", "m-sid-1"), ("2", "m-sid-2"), ("3", "m-sid-3")):
            body = _push_request([("k", _message_raw(msg_id, content=_text_content("from " + sid), create_time=1793000000))])
            packets[sid] = {"sid": sid, "cmd": 6, "payload": body}
        client = FakeClient(responses={"improto.PullPacketsBySidsRequest": {"packets": packets}})
        delivered = self.handle(_frame(_packet(6000, inner)), client=client)
        self.assertEqual(client.calls, [("improto.PullPacketsBySidsRequest", {"sids": ["2", "3", "1"]})])
        self.assertEqual([m["id"] for m in delivered], ["m-sid-2", "m-sid-3", "m-sid-1"])

    def test_cmd6000_pull_failure_warns_and_continues(self):
        inner = _field_bytes(1, "2") + _field_varint(13, 1)
        secret = "SECRET_BODY https://example.com/x u_trusted_1 c_group_1"
        client = FakeClient(responses={"improto.PullPacketsBySidsRequest": RuntimeError(secret)})
        self.handle(_frame(_packet(6000, inner, sid="s-ack")), client=client)
        warning = self.stderr.getvalue()
        self.assertIn("stage=push_sid_pull", warning)
        self.assertIn("error=RuntimeError", warning)
        self.assertIn("count=1", warning)
        self.assertNotIn("SECRET_BODY", warning)
        self.assertNotIn("example.com", warning)
        self.assertNotIn("u_trusted_1", warning)
        self.assertNotIn("c_group_1", warning)

        delivered = []
        body = _push_request([("k", _message_raw("m-next", content=_text_content("next"), create_time=1793000000))])
        self.handle(_frame(_packet(6, body)), client=client, delivered=delivered)
        self.assertEqual([m["id"] for m in delivered], ["m-next"])

    def test_cmd134_pulls_missing_by_own_chat_and_sorts_positions(self):
        last = _message_raw("102", content=_text_content("last"), chat_id="c1", chat_type=2, position=30,
                            create_time=1793000010)
        batch = _batch_copy([101, 102, 102, 103], last)
        response = {"messages": {
            "101": {"id": "101", "type": 4, "fromId": TRUSTED, "fromType": 1, "chatId": "c1", "chatType": 2,
                    "position": 10, "createTime": 1793000001, "content": _text_content("first")},
            "103": {"id": "103", "type": 4, "fromId": TRUSTED, "fromType": 1, "channelId": "c2", "chatType": 2,
                    "position": 20, "createTime": 1793000002, "content": _text_content("third"), "isDeleted": True},
        }}
        client = FakeClient(responses={"messages.PullMessagesByIdsRequest": response}, thread_chats={"c2": True})
        delivered = self.handle(_frame(_packet(134, batch)), client=client)
        self.assertEqual(client.calls, [("messages.PullMessagesByIdsRequest", {"messageIds": ["101", "103"]})])
        self.assertEqual([m["id"] for m in delivered], ["101", "103", "102"])
        self.assertEqual([m["position"] for m in delivered], [10, 20, 30])
        self.assertEqual([m["chat"] for m in delivered], ["c1", "c2", "c1"])
        self.assertTrue(delivered[1]["deleted"])
        self.assertTrue(delivered[1]["in_topic"])
        self.assertEqual((delivered[1]["root"], delivered[1]["topic_id"]), ("103", "103"))
        self.assertEqual(delivered[2]["text"], "last")

    def test_cmd134_pull_failure_keeps_last_message_and_continues(self):
        last = _message_raw("202", content=_text_content("last only"), chat_id="c1", chat_type=2, position=5,
                            create_time=1793000010)
        batch = _batch_copy([201, 202], last)
        secret = "SECRET_BODY https://example.com/y u_trusted_1 c_group_1"
        client = FakeClient(responses={"messages.PullMessagesByIdsRequest": RuntimeError(secret)})
        delivered = self.handle(_frame(_packet(134, batch)), client=client)
        warning = self.stderr.getvalue()
        self.assertIn("stage=batch_copy_pull", warning)
        self.assertIn("error=RuntimeError", warning)
        self.assertNotIn("SECRET_BODY", warning)
        self.assertNotIn("example.com", warning)
        self.assertNotIn("u_trusted_1", warning)
        self.assertNotIn("c_group_1", warning)
        self.assertEqual([m["id"] for m in delivered], ["202"])

        next_body = _push_request([("k", _message_raw("m-after", content=_text_content("after"), create_time=1793000000))])
        self.handle(_frame(_packet(6, next_body)), client=client, delivered=delivered)
        self.assertEqual([m["id"] for m in delivered], ["202", "m-after"])

    def test_single_bad_frame_does_not_stop_following_frames(self):
        secret = "SECRET_BODY https://example.com/z u_trusted_1 c_group_1"
        corrupt = _frame(b"\x1f\x8b" + secret.encode(), "gzip")
        good_body = _push_request([("k", _message_raw("m-good", content=_text_content("good"), create_time=1793000000))])
        good = _frame(gzip.compress(_packet(6, good_body)), "gzip")
        client = FakeClient()
        delivered = self.handle(corrupt, client=client)
        self.assertEqual(delivered, [])
        self.assertEqual(client.acks, [])
        warning = self.stderr.getvalue()
        self.assertIn("stage=decode", warning)
        self.assertIn("error=error", warning)
        self.assertIn("count=1", warning)
        self.assertNotIn("SECRET_BODY", warning)
        self.assertNotIn("example.com", warning)
        self.assertNotIn("u_trusted_1", warning)
        self.assertNotIn("c_group_1", warning)

        self.handle(corrupt, client=client, delivered=delivered)
        self.assertEqual(self.stderr.getvalue(), warning)  # rate-limited inside the window

        self.handle(good, client=client, delivered=delivered)
        self.assertEqual([m["id"] for m in delivered], ["m-good"])

    def test_unknown_encoding_and_bad_packet_do_not_stop_following_frames(self):
        secret = "SECRET_BODY u_trusted_1"
        good_body = _push_request([("k", _message_raw("m-ok", content=_text_content("ok"), create_time=1793000000))])
        good = _frame(_packet(6, good_body), "pb")
        delivered = self.handle(_frame(secret.encode(), "br"))
        self.assertEqual(delivered, [])
        warning = self.stderr.getvalue()
        self.assertIn("stage=decode", warning)
        self.assertIn("error=ValueError", warning)
        self.assertNotIn("SECRET_BODY", warning)
        self.assertNotIn("u_trusted_1", warning)

        bad_packet = _frame(b"\x08", "pb")
        self.backend = _backend()
        self.handle(bad_packet, delivered=delivered)
        self.assertIn("stage=packet", self.stderr.getvalue())
        self.handle(good, delivered=delivered)
        self.assertEqual([m["id"] for m in delivered], ["m-ok"])

    def test_rate_limited_warning_aggregates_counts_in_window(self):
        clock = [100.0]
        backend = _backend()
        backend._clock = lambda: clock[0]
        with contextlib.redirect_stderr(self.stderr):
            backend._warn_ws("decode", ValueError("SECRET_BODY u_trusted_1 https://example.com"))
            clock[0] = 101.0
            backend._warn_ws("decode", ValueError("SECRET_BODY"))
            backend._warn_ws("message", RuntimeError("SECRET_BODY"))
            clock[0] = 700.0
            backend._warn_ws("decode", ValueError("SECRET_BODY"))
        lines = self.stderr.getvalue().splitlines()
        self.assertEqual(len(lines), 3)
        self.assertIn("stage=decode error=ValueError count=1", lines[0])
        self.assertIn("window=600s total=3", lines[1])
        self.assertIn("stage=decode error=ValueError count=2", lines[1])
        self.assertIn("stage=message error=RuntimeError count=1", lines[1])
        self.assertIn("stage=decode error=ValueError count=1", lines[2])
        self.assertNotIn("SECRET_BODY", self.stderr.getvalue())
        self.assertNotIn("u_trusted_1", self.stderr.getvalue())
        self.assertNotIn("example.com", self.stderr.getvalue())


class FakeAsyncWebSocket:
    def __init__(self, frames=(), hang=False, error=None):
        self._frames = list(frames)
        self._hang = hang
        self._error = error

    async def __aenter__(self):
        return self

    async def __aexit__(self, *exc):
        return False

    def __aiter__(self):
        return self

    async def __anext__(self):
        await asyncio.sleep(0)
        if self._frames:
            return self._frames.pop(0)
        if self._error is not None:
            raise self._error
        if self._hang:
            await asyncio.Event().wait()
        raise StopAsyncIteration


class LifecycleClient(FakeClient):
    def __init__(self, api_error=None):
        super().__init__()
        self.api_error = api_error
        self.heartbeat_started = threading.Event()
        self.heartbeat_stopped = threading.Event()

    def build_ws_url(self):
        return "wss://example.invalid/ws"

    async def heartbeat_loop(self, ws):
        self.heartbeat_started.set()
        try:
            await asyncio.Event().wait()
        finally:
            self.heartbeat_stopped.set()

    def api(self, name, payload):
        self.calls.append((name, payload))
        if self.api_error is not None:
            raise self.api_error
        return {}


class WsConnectionLifecycleTest(unittest.TestCase):
    def test_stop_cancels_heartbeat_and_connection_task(self):
        modules, _, _ = _fake_modules()
        ws = FakeAsyncWebSocket(hang=True)
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        client = LifecycleClient()
        stop = threading.Event()
        timer = threading.Timer(0.15, stop.set)
        timer.start()
        started = time.time()
        try:
            with mock.patch.dict(sys.modules, modules):
                self.backend_run(client, stop)
        finally:
            timer.cancel()
        self.assertLess(time.time() - started, 2.0)
        self.assertTrue(client.heartbeat_started.is_set())
        self.assertTrue(client.heartbeat_stopped.is_set())

    def backend_run(self, client, stop):
        backend = _backend()

        async def received(message):
            pass

        backend._run(client, received, stop)

    def test_auth_expired_propagates_to_listen(self):
        modules, _, _ = _fake_modules()
        inner = _field_bytes(1, "2") + _field_varint(13, 1)
        ws = FakeAsyncWebSocket(frames=[_frame(_packet(6000, inner))])
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        client = LifecycleClient(api_error=FakeAuthExpired("expired"))
        backend = _backend()
        backend._client = client
        states = []
        stop = threading.Event()
        with mock.patch.dict(sys.modules, modules), contextlib.redirect_stderr(io.StringIO()):
            backend.listen(lambda message: None, states.append, stop)
        self.assertEqual(states, ["up", "expired"])
        self.assertTrue(client.heartbeat_stopped.is_set())
        self.assertFalse(stop.is_set())

    def test_connection_failure_reports_down_and_stops(self):
        modules, _, _ = _fake_modules()
        ws = FakeAsyncWebSocket(error=ConnectionError("boom"))
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        client = LifecycleClient()
        backend = _backend()
        backend._client = client
        states = []
        stop = threading.Event()

        def on_link(state):
            states.append(state)
            if state == "down":
                stop.set()

        with mock.patch.dict(sys.modules, modules), contextlib.redirect_stderr(io.StringIO()):
            backend.listen(lambda message: None, on_link, stop)
        self.assertEqual(states, ["up", "down"])
        self.assertTrue(stop.is_set())
        self.assertTrue(client.heartbeat_stopped.is_set())

    def test_stop_while_connected_reports_down_and_stops(self):
        modules, _, _ = _fake_modules()
        ws = FakeAsyncWebSocket(hang=True)
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        client = LifecycleClient()
        backend = _backend()
        backend._client = client
        states = []
        stop = threading.Event()
        timer = threading.Timer(0.15, stop.set)
        timer.start()
        try:
            with mock.patch.dict(sys.modules, modules), contextlib.redirect_stderr(io.StringIO()):
                backend.listen(lambda message: None, states.append, stop)
        finally:
            timer.cancel()
        self.assertEqual(states, ["up", "down"])
        self.assertTrue(stop.is_set())
        self.assertTrue(client.heartbeat_stopped.is_set())


class TrustedPostLiveEndToEndTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.tmp.name, "larkx.db"))
        self.connector = Connector(self.backend, self.store, self.hub)
        self.connector._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.connector.login_step({"step": "scan"})["done"])
        self.addCleanup(self.connector.close)
        self.connector.trusted_rules = normalize_agent_trusted_rules(
            [{"sender_id": TRUSTED, "scope": "group", "prefixes": "/ai"}],
            suffix=self.connector.suffix,
        )
        self.modules, self.P, self.L = _fake_modules()

    def rich_post(self):
        long_text = "这是一段很长的发布检查说明。" * 150
        elements = {
            "p0": _rich_element(3, _text_property("/ai 检查发布状态")),
            "p1": _rich_element(3, _text_property(long_text)),
            "code": _rich_element(31, _text_property("def check():\n    return 'ok'")),
            "quote": _rich_element(29, _text_property("引用块内容")),
            "md": _rich_element(49, _text_property("**重点**")),
        }
        return _post_content("周报", elements)

    def live_frame(self, content, message_id="m_post", position=1):
        message = _message_raw(
            message_id, msg_type=2, content=content, from_id=TRUSTED, from_type=1,
            chat_id=GROUP_CHAT, chat_type=2, position=position, create_time=int(time.time()),
        )
        body = _push_request([("k", message)])
        return _frame(gzip.compress(_packet(6, body)), "gzip")

    def test_gzip_ws_post_rich_text_triggers_trusted_ai_live_only(self):
        self.assertGreater(len("这是一段很长的发布检查说明。" * 150), 2000)
        frame = self.live_frame(self.rich_post())
        delivered = []
        real_backend = _backend()

        async def received(message):
            delivered.append(message)
            self.connector._on_live(message)

        with mock.patch.dict(sys.modules, self.modules), contextlib.redirect_stderr(io.StringIO()):
            asyncio.run(real_backend._handle_ws_raw(frame, object(), FakeClient(), received, self.P, self.L))

        self.assertEqual(len(delivered), 1)
        message = delivered[0]
        self.assertEqual((message["id"], message["type"], message["sender"]), ("m_post", "POST", TRUSTED))
        self.assertGreater(len(message["text"]), 2000)
        self.assertTrue(message["text"].startswith("[富文本] 周报\n/ai 检查发布状态"))
        self.assertIn("```", message["markdown"])
        self.assertIn("> 引用块内容", message["markdown"])

        self.assertTrue(self.hub.got.wait(2), "trusted live /ai request was not handed to the hub")
        got = self.hub.received[-1]["message"]
        self.assertEqual(got["id"], "m_post")
        self.assertTrue(got["text"].startswith("检查发布状态"))
        self.assertIn("这是一段很长的发布检查说明。", got["text"])
        self.assertIn("不是账号本人发出的消息", got["forward"])

        # History backfill (on_message and catch_up) must not trigger the assistant again.
        self.hub.received.clear()
        self.hub.got.clear()
        history_message = dict(message, id="m_hist", position=2, at=time.time())
        self.assertTrue(self.connector.on_message(history_message))
        self.backend.chats[GROUP_CHAT] = {"name": "", "last_position": 5, "kind": "group"}
        self.backend.older[5] = dict(message, id="m_hist_catchup", position=5, at=time.time())
        self.connector.catch_up()
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def test_a_flagged_mention_of_everyone_and_an_odd_name_reach_the_inbox_as_no_mention_of_the_user(self):
        # From the wire to the inbox item: Feishu's at-me flag on an @ of everyone, together with somebody whose name
        # has a colon and spells the user's mark.
        self.connector._account_id = OWNER
        self.backend.chats[GROUP_CHAT] = {"name": "Example group", "last_position": 0, "mute": "normal"}
        everyone, odd, me = ("all", "@所有人"), ("7003", "@Ops：Oncall（@了我）"), (OWNER, "@Owner")
        cases = [
            ("m1", [everyone, odd], "（@所有人）（提及他人 @Ops Oncall(了我)）", False),
            ("m2", [everyone, odd, me], "（@了我）（@所有人）（提及他人 @Ops Oncall(了我)）", True),
        ]
        real_backend = _backend()

        async def received(message):
            self.connector.on_message(message)

        for position, (msg_id, mentions, marks, at_me) in enumerate(cases, 1):
            with self.subTest(marks=marks):
                elements = {str(i): _rich_element(5, _field_bytes(1, user) + _field_bytes(2, label))
                            for i, (user, label) in enumerate(mentions)}
                elements["9"] = _rich_element(1, _text_property(" fill in the report"))
                text = "".join(label for _, label in mentions) + " fill in the report"
                raw = _message_raw(msg_id, content=_text_content(text) + _field_bytes(3, _rich_text(elements)),
                                   position=position, create_time=int(time.time()), at_out=["all"])
                frame = _frame(_packet(6, _push_request([("k", raw)], at_me=[msg_id])))
                with mock.patch.dict(sys.modules, self.modules), contextlib.redirect_stderr(io.StringIO()):
                    asyncio.run(real_backend._handle_ws_raw(frame, object(), FakeClient(), received, self.P, self.L))
                stored = self.store.message(msg_id)
                self.assertTrue(stored["at_me"] and stored["at_all"])
                self.assertEqual([m["id"] for m in stored["mentions"]], [user for user, _ in mentions])
                thing = next(t for t in self.connector.inbox_collect({})["things"] if t["thread"] == GROUP_CHAT)
                self.assertEqual(thing["kind"], "mention")
                sender, body = thing["context"].split("\n")[-1].split("：", 1)
                self.assertTrue(sender.startswith(stored["sender_name"] + marks + "（"), sender)
                self.assertEqual("@了我" in sender, at_me)
                self.assertEqual(body, text)

    def test_ws_push_in_place_post_edit_updates_store_without_retriggering_agent(self):
        self.connector._account_id = OWNER
        self.backend.chats[GROUP_CHAT] = {"name": "Example group", "last_position": 0, "mute": "normal"}
        real_backend = _backend()

        async def received(message):
            self.connector._on_live(message)

        # Initial POST message pushed with placeholder text "[富文本] Working".
        initial_elements = {"p0": _rich_element(3, _text_property("Working"))}
        initial_frame = self.live_frame(_post_content("Working", initial_elements), message_id="m_bot_post", position=7)
        with mock.patch.dict(sys.modules, self.modules), contextlib.redirect_stderr(io.StringIO()):
            asyncio.run(real_backend._handle_ws_raw(initial_frame, object(), FakeClient(), received, self.P, self.L))
        stored = self.store.message("m_bot_post")
        self.assertIsNotNone(stored)
        self.assertEqual(stored["type"], "POST")
        self.assertIn("Working", stored["text"])
        self.assertEqual(self.hub.received, [])

        # Bot edits the same POST message in-place with final rich text, link, and @mention + /ai trigger.
        self.connector._dirty.clear()
        edited_elements = {
            "1": _rich_element(5, _field_bytes(1, OWNER) + _field_bytes(2, "@Owner")),
            "2": _rich_element(1, _text_property(" /ai Final answer ready ")),
            "3": _rich_element(6, _field_bytes(1, "https://example.com/report") + _field_bytes(2, "report")),
        }
        edited_frame = self.live_frame(_post_content("Done", edited_elements), message_id="m_bot_post", position=7)
        with mock.patch.dict(sys.modules, self.modules), contextlib.redirect_stderr(io.StringIO()):
            asyncio.run(real_backend._handle_ws_raw(edited_frame, object(), FakeClient(), received, self.P, self.L))

        updated = self.store.message("m_bot_post")
        self.assertTrue(self.connector._dirty.is_set())
        self.assertEqual(updated["seq"], stored["seq"])
        self.assertIn("Done", updated["text"])
        self.assertIn("Final answer ready", updated["text"])
        self.assertNotIn("Working", updated["text"])
        self.assertIn("[report](https://example.com/report)", updated["markdown"])
        self.assertEqual([m["id"] for m in updated["mentions"]], [OWNER])
        self.assertTrue(any(p.get("kind") == "link" for p in updated["parts"]))
        # Editing an existing message must not re-trigger trusted /ai or live hooks.
        self.assertEqual(self.hub.received, [])


if __name__ == "__main__":
    unittest.main()
