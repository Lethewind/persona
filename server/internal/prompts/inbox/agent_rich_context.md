{{with .RichContext}}{{if or $.OwnerStyleSamples $.OwnerStyleProfile $.ToneCard (and (not $.KB) (not $.Notes))}}
{{end}}
{{if eq $.Language "日本語"}}<persona-context kind="context" title="ローカル補完コンテキスト（非公開参考メモ。事実確認と背景把握にのみ使用し、私的情報・他チャットの非公開情報・内部 ID は返信に出さない）">
{{- if or .Now .ReplyTarget .ReplyTo}}
## 返信の基準情報
{{- with .Now}}
- 最新メッセージ時刻：{{ctx .}}
{{- end}}{{- with .ReplyTarget}}
- 直接の対象：{{ctx .}}
{{- end}}{{- with .ReplyTo}}
- 送信先：{{ctx .}}
{{- end}}
{{- end}}
{{- with .PersonInfo}}
## 相手のメタ情報{{with $.RichContext.PersonName}} · {{ctx .}}{{end}}
{{ctx .}}
{{- end}}
{{- with .Projects}}
## 関連プロジェクトの最新進捗
{{- range .}}
### {{ctx .Name}}
{{- with .Summary}}
{{ctx .}}
{{- end}}{{- with .Recent}}
直近の記録：
{{- range .}}
{{ctx .}}
{{- end}}{{- end}}
{{- end}}
{{- end}}
{{- with .Tasks}}
## 進行中・直近の関連タスク（参考要約）
{{- range .}}
- {{ctx .Title}}（{{ctx .State}}）{{with .Detail}}：{{ctx .}}{{end}}
{{- end}}
{{- end}}
{{- with .ExtraHistory}}
## この会話の少し前のやり取り（ナレッジベースより）
{{ctx .}}
{{- end}}
</persona-context>{{else if $.Language}}<persona-context kind="context" title="Local supplemental context (private reference only; use to ground facts and scope; never disclose private notes, other chats, or internal IDs in replies)">
{{- if or .Now .ReplyTarget .ReplyTo}}
## Message anchor
{{- with .Now}}
- Latest message time: {{ctx .}}
{{- end}}{{- with .ReplyTarget}}
- Direct target: {{ctx .}}
{{- end}}{{- with .ReplyTo}}
- Destination: {{ctx .}}
{{- end}}
{{- end}}
{{- with .PersonInfo}}
## Sender metadata{{with $.RichContext.PersonName}} · {{ctx .}}{{end}}
{{ctx .}}
{{- end}}
{{- with .Projects}}
## Relevant project updates
{{- range .}}
### {{ctx .Name}}
{{- with .Summary}}
{{ctx .}}
{{- end}}{{- with .Recent}}
Recent timeline:
{{- range .}}
{{ctx .}}
{{- end}}{{- end}}
{{- end}}
{{- end}}
{{- with .Tasks}}
## Active & recent related tasks
{{- range .}}
- {{ctx .Title}} ({{ctx .State}}){{with .Detail}}: {{ctx .}}{{end}}
{{- end}}
{{- end}}
{{- with .ExtraHistory}}
## Earlier messages in this same conversation (from knowledge base)
{{ctx .}}
{{- end}}
</persona-context>{{else}}<persona-context kind="context" title="本地补充上下文（仅供首轮对齐背景与事实核对，严禁外泄私密备注、其他会话隐私或内部编号）">
{{- if or .Now .ReplyTarget .ReplyTo}}
## 当前消息锚点
{{- with .Now}}
- 最新消息时间：{{ctx .}}
{{- end}}{{- with .ReplyTarget}}
- 直接回应对象：{{ctx .}}
{{- end}}{{- with .ReplyTo}}
- 发送位置：{{ctx .}}
{{- end}}
{{- end}}
{{- with .PersonInfo}}
## 发件人元信息{{with $.RichContext.PersonName}} · {{ctx .}}{{end}}
{{ctx .}}
{{- end}}
{{- with .Projects}}
## 关联项目最新进展
{{- range .}}
### {{ctx .Name}}
{{- with .Summary}}
{{ctx .}}
{{- end}}{{- with .Recent}}
近期动态：
{{- range .}}
{{ctx .}}
{{- end}}{{- end}}
{{- end}}
{{- end}}
{{- with .Tasks}}
## 活跃与近期相关待办（已脱敏）
{{- range .}}
- {{ctx .Title}}（{{ctx .State}}）{{with .Detail}}：{{ctx .}}{{end}}
{{- end}}
{{- end}}
{{- with .ExtraHistory}}
## 本会话更早的相关对话（知识库）
{{ctx .}}
{{- end}}
</persona-context>{{end}}{{end}}
