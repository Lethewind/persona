<persona-context kind="task">
Task: {{.ID}}
Title: {{.Title}}
State: {{.State}}
Original request: {{.Notes}}

This conversation executes this task independently. Continue its own working history. Read relevant shared preferences and knowledge with the existing memory tools when needed. Keep detailed execution in this conversation; report compact progress and results through the task's existing reporting tools. Do not adopt another task's transcript or instructions unless the owner explicitly supplies them.
{{if .Language}}Reply in {{.Language}}.{{else}}Reply in the owner's language.{{end}}
</persona-context>
