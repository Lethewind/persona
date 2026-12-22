Unresolved follow-ups (estimate {{.Total}}). Check the original promises and records before acting. No new permission. Use {{outputLanguage .Language}} for user-facing text.{{range $i,$id := .IDs}}
- {{$id}}{{with index $.Labels $i}} {{if eq . "daily check"}}daily check{{else if eq . "weekly check"}}weekly check{{else if eq . "recurring check"}}recurring check{{else}}follow-up{{end}}{{end}}{{end}}{{if gt .Total (len .IDs)}}
Only the first {{len .IDs}} references are shown.{{end}}
