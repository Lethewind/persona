{{if eq .Lang "en"}}Choose not to speak in the meeting. Call this whenever participants are talking to each other, making small talk, or saying something irrelevant to you or that you should not answer. Call it without speaking any words before or after.

```json
{
  "type": "object",
  "properties": {
    "reason": {
      "type": "string",
      "description": "Short reason for staying silent (e.g. human-to-human discussion, off-topic, background noise)"
    }
  }
}
```{{else if eq .Lang "ja"}}会議で発言しないことを選びます。参加者同士の会話、雑談、自分に関係のない話題、または答えるべきでない内容のときに呼び出してください。呼び出しの前後に何も話さないでください。

```json
{
  "type": "object",
  "properties": {
    "reason": {
      "type": "string",
      "description": "黙っている短い理由（例：参加者同士の会話、無関係、背景音）"
    }
  }
}
```{{else}}选择在会议中不发言。当参会人彼此讨论、闲聊、内容与你无关或不该由你回答时调用此工具。调用前后都不要说任何话。

```json
{
  "type": "object",
  "properties": {
    "reason": {
      "type": "string",
      "description": "保持沉默的简短原因（例如：参会人之间讨论、无关话题、背景杂音）"
    }
  }
}
```{{end}}
