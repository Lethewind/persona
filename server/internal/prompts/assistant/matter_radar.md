Open matters {{.Matters}}, unassigned {{.Violations}}, overdue handoffs {{.Overdue}}, background jobs {{.Jobs}} (alerts {{.Alerts}})
{{- if or .PrivateViolations .PrivateOverdue .PrivateAlerts}}
Of which private · violations={{.PrivateViolations}} overdue={{.PrivateOverdue}} alerts={{.PrivateAlerts}}{{end}}
{{- range .Items}}
- {{.Kind}} {{.ID}} {{printf "%q" .Title}} · {{.Owner}}{{with .Destination}} → {{.}}{{end}} · {{.State}}{{with .Reason}} ({{.}}){{end}} · {{.Minutes}}m{{end}}
