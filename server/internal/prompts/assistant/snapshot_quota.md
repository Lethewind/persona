{{- if or .Accounts .Guardrails -}}
{{range $i, $a := .Accounts}}{{if $i}} | {{end}}{{ctx $a.Name}}{{with $a.Where}}[{{range $j, $w := .}}{{if $j}}, {{end}}{{ctx $w}}{{end}}]{{end}}{{if $a.Stale}} (stale: read {{$a.SampledAt.Format "01-02 15:04"}}){{end}}{{if $a.Failed}} (last read failed: earlier numbers){{end}}{{range $j, $w := $a.Windows}}{{if $j}};{{end}} {{with $w.Model}}{{ctx .}} {{end}}{{$w.Label}} {{if ge $w.Used 100}}used up{{else}}{{$w.Used}}%{{end}}{{if not $w.Resets.IsZero}}, resets {{$w.Resets.Format "01-02 15:04"}} ({{if $w.Days}}{{$w.Days}}d{{else if $w.Hours}}{{$w.Hours}}h{{else}}<1h{{end}} left){{end}}{{end}}{{end}}{{with .More}} | {{.}} more {{if eq . 1}}account{{else}}accounts{{end}}{{end}}{{range $i, $g := .Guardrails}}{{if or $.Accounts $.More $i}} | {{end}}{{ctx .Provider}} guardrail {{.Level}}{{if .Warning}} (warning){{end}}{{end}}
{{- else -}}
no computer or gateway reported any (unknown, not unlimited)
{{- end}}
