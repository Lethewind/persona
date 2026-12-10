{{if eq .Language "日本語"}}{{if .AutoStarted}}{{if .Continued}}自動起動設定により既存の Agent に続行指示を送りました（{{.Machine}} の会話 {{.Session}}）。指示：{{else}}自動起動設定により Agent が起動しました（{{.Machine}} の会話 {{.Session}}）。指示：{{end}}{{else}}{{if .Continued}}{{.Owner}}が確認し、既存の Agent に続行指示を送りました（{{.Machine}} の会話 {{.Session}}）{{else}}{{.Owner}}が確認し、Agent が起動しました（{{.Machine}} の会話 {{.Session}}）{{end}}。指示{{if .Edited}}（{{.Owner}}が編集）{{end}}：{{end}}
{{.Text}}

停止時に最後の発言か失敗理由が届くので、そのとき提案してください。今は inbox_suggest に recap だけを渡して要約を更新します。{{else if .Language}}{{if .AutoStarted}}{{if .Continued}}Follow-up instructions were sent automatically to the existing Agent per {{.Owner}}'s auto-start setting (session {{.Session}} on {{.Machine}}). Instructions:{{else}}The Agent started automatically per {{.Owner}}'s auto-start setting (session {{.Session}} on {{.Machine}}). Instructions:{{end}}{{else}}{{if .Continued}}{{.Owner}} confirmed; follow-up instructions were sent to the existing Agent (session {{.Session}} on {{.Machine}}){{else}}{{.Owner}} confirmed; the Agent has started (session {{.Session}} on {{.Machine}}){{end}}. Instructions{{if .Edited}} (edited by {{.Owner}}){{end}}:{{end}}
{{.Text}}

When it stops, you will receive its final words or failure reason, then submit a suggestion. For now call inbox_suggest with recap only to update the summary.{{else}}{{if .AutoStarted}}{{if .Continued}}已按{{.Owner}}的自动启动设置向原 Agent 发送后续指令（{{.Machine}} 上的会话 {{.Session}}），指令：{{else}}Agent 已按{{.Owner}}的自动启动设置自动开启（{{.Machine}} 上的会话 {{.Session}}），指令：{{end}}{{else}}{{if .Continued}}{{.Owner}}确认了，已向原 Agent 发送后续指令（{{.Machine}} 上的会话 {{.Session}}）{{else}}{{.Owner}}确认了，Agent 已经开了（{{.Machine}} 上的会话 {{.Session}}）{{end}}，指令{{if .Edited}}（{{.Owner}}改过）{{end}}：{{end}}
{{.Text}}

它停下来时，你会收到它最后说的话或失败原因，那时再交建议。现在调 inbox_suggest 只给 recap 更新总结。{{end}}
