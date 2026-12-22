{{- /* A question a continuous (online) meeting call hands its meeting's room (voice/send.go, #30001). The call listens
to the whole meeting, so anyone in it may have said the question: the block in front says so, and the room's rules
(meeting/room_claude) read it as a heard question, never the owner's own. The question follows word for word, as the
call heard it: the call finds its message by that text. The call's snapshot (voice/meeting.go roomRecent) leaves such
a message out, as it does a heard ask (IsMeetingRoomSpeech). A push-to-talk call's question is the owner's own and
goes bare. */ -}}
<persona-context kind="meeting-speech" title="Said aloud in the online meeting" url="">
The question below was said aloud in the online meeting and recognized from speech: anyone in the meeting may have asked it.
</persona-context>
{{.Question}}
