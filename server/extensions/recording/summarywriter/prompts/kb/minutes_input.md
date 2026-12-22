{{template "kb/minutes_meeting" .}}{{if gt .Parts 1}}This is part {{.Part}} of {{.Parts}}.
{{end}}
Transcript:
{{.Transcript}}
