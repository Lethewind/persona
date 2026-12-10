{{if eq .Language "日本語"}}{{.Owner}}の発言：{{.Text}}

{{.Owner}}の指示に沿って対応を考え直し、inbox_suggest で新しい提案を提出してください。この件の対応履歴に既存の Agent があり、その成果物への修正や追加の指示であれば、kind agent にその Agent の machine と session を渡して文脈を引き継ぐことを優先してください。新規に読み取り専用の調査・確認だけを行う場合は、readonly: true と軽量な tier を優先します。{{else if .Language}}{{.Owner}} says: {{.Text}}

Reconsider the matter as {{.Owner}} directed and call inbox_suggest with a new suggestion. If this matter already has a linked Agent and {{.Owner}} is asking to revise or build on its output, prefer kind agent with that Agent's machine and session to continue with its existing context; when starting a new Agent for a read-only lookup, prefer readonly: true and a lightweight tier.{{else}}{{.Owner}}说：{{.Text}}

照{{.Owner}}说的重新处理，调 inbox_suggest 交一条新的建议。若本事项处理链条上已有派出的 Agent 且{{.Owner}}是在对其产物提修改或补充意见，优先用 kind agent 传入原 Agent 的 machine 和 session 续跑复用上下文；若只需只读查数或核查，新开 Agent 时优先传 readonly: true 与轻量档位 tier。{{end}}
