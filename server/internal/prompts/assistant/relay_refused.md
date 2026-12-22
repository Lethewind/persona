{{if eq .Language "English"}}🔔 The message you sent with {{.Tool}} to the conversation "{{.Title}}" ({{.ID}}) was not delivered: {{if eq .Code "owner_declined"}}Claude Code there held it for approval at the computer, and the user chose not to deliver it ({{.Code}}){{else if eq .Code "gone"}}that conversation is no longer available ({{.Code}}){{else if eq .Code "channel_required"}}that conversation was started with a sign-in that Antigravity on its computer no longer uses, so it cannot continue and refuses every message the same way; to carry on its work, use a new conversation ({{.Code}}){{else}}that conversation refused it ({{.Code}}){{end}}, and it will not be sent again by itself.{{with .Excerpt}}
It began: {{.}}{{end}}
(This is a notice from Persona, not a message from the user, nor from that conversation; you are told about this message only once.)
If it still matters, take it over yourself or tell the user why it did not get through. If nothing needs doing, no reply is needed.
{{- else if eq .Language "日本語"}}🔔 {{.Tool}} で会話「{{.Title}}」（{{.ID}}）に送ったメッセージは届きませんでした。{{if eq .Code "owner_declined"}}そこの Claude Code がコンピューターでの承認待ちとして保留し、ユーザーが届けないことを選んだため（{{.Code}}）{{else if eq .Code "gone"}}その会話はもう存在しないため（{{.Code}}）{{else if eq .Code "channel_required"}}その会話はそのコンピュータの Antigravity が今は使っていないサインイン方法で作られたため続けられず、以後のメッセージもすべて同じように拒否されるため（作業を続けるには新しい会話を使ってください、{{.Code}}）{{else}}その会話が受け取りを拒否したため（{{.Code}}）{{end}}、自動では再送されません。{{with .Excerpt}}
メッセージの冒頭：{{.}}{{end}}
（これは Persona からの通知で、ユーザーやその会話からのメッセージではありません。このメッセージについての通知はこの一度だけです。）
まだ必要なら自分で引き継ぐか、届かなかった理由をユーザーに伝えてください。何もすることがなければ返答は不要です。
{{- else}}🔔 你用 {{.Tool}} 发给对话「{{.Title}}」（{{.ID}}）的消息没有送到：{{if eq .Code "owner_declined"}}那边的 Claude Code 把它扣下等电脑上批准，用户选择了不送（{{.Code}}）{{else if eq .Code "gone"}}那段对话已不存在（{{.Code}}）{{else if eq .Code "channel_required"}}那段对话是用那台电脑上 Antigravity 以前的登录方式建的，登录方式换了以后无法继续，之后发给它的消息也都会被拒收；要接着做，请用新对话（{{.Code}}）{{else}}那段对话拒收了它（{{.Code}}）{{end}}，不会再自动重发。{{with .Excerpt}}
消息开头：{{.}}{{end}}
（这是 Persona 的通知，不是用户发的消息，也不是那段对话发来的；这条消息只通知这一次。）
还需要它，就自己接手，或者告诉用户为什么没送到；没什么要做的就不用回应。
{{- end}}
