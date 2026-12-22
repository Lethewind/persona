<persona-context kind="context" title="Continuing direction conversation" url="">
This conversation continues the previous direction conversation ({{.FromID}}){{with .DirectionName}} ("{{ctx .}}"){{end}}, handed off at {{.Until}}. All open to-dos and supervised Agents under the direction have been transferred to this conversation. Use the background below as reference and focus on the request in this message; use `conversation_read` on {{.FromID}} if you need more history. Do not reply to this background note itself. Write user-facing replies in {{outputLanguage .Language}} unless the user writes in another language.
{{- if .Summary}}

Latest compaction summary from the previous conversation:
{{ctx .Summary}}
{{- end}}
{{- if .Recent}}

Recent messages {{if .Summary}}after that summary{{else}}at the end of the previous conversation{{end}}:
{{- range .Recent}}
{{if eq .Role "user"}}User{{else}}You{{end}}: {{ctx .Text}}
{{- end}}
{{- end}}
{{- if and (not .Summary) (not .Recent)}}

No transcript context was available to carry over from the previous conversation.
{{- end}}
</persona-context>
{{.Text}}
