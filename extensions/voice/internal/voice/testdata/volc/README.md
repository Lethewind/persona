# Volcengine realtime dialogue frames

The server frames the `volc` dialect's tests replay (`volc_wire_test.go`), written from Volcengine's documentation of
its realtime dialogue (Seeduplex, the full-duplex end-to-end realtime speech page, updated 2026-12-04) since no key was used to record them:
`turn.jsonl` is one turn (the session starts, the user's words are heard, the model answers in text and PCM16 at
24 kHz, the response ends), `others.jsonl` a function call, a reply cut off and two errors. The words are made up
markers; the audio is a made-up 20 ms tone. Replace them with frames recorded on a real key when one is checked
(docs/lessons/voice.md "Volcengine").
