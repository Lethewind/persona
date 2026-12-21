{{if and .Language (ne .Language "zh-Hans") (ne .Language "简体中文")}}{{if eq .Language "日本語"}}{{if .PendingApprovalFiles}}このターンで作成・更新したファイルに承認待ち・ユーザー判断待ちの印（{{join .PendingApprovalFiles "、"}}）が含まれていますが、終了記録に unblock: user と対象ファイルパスを含む waiting または missing がないため、停止を一時的に保留しています。新しい作業やpush・merge・デプロイ・他者への連絡をしないでください。下の形式の終了記録に unblock: user と正確なファイルパスを含む waiting または missing を補って停止することだけを行ってください。{{else}}このターンでファイルを変更するかコマンドを実行しましたが、最後の返答に終了記録がないため、停止を一時的に保留しています。記録を補うために新しい作業やpush・merge・デプロイ・他者への連絡をしないでください。結論を変えずに最後の返答を書き直し、末尾に下の形式の記録を追加して停止することだけを行ってください。{{end}}

{{.Form}}

{{template "agents/closeout_rules" .}}{{else}}{{if .PendingApprovalFiles}}Files produced or updated this turn contain pending-approval markers ({{join .PendingApprovalFiles ", "}}), but your closeout did not declare unblock: user with waiting or missing naming the exact file path, so your stop is temporarily held. Do not start new work or push, merge, deploy or message anyone. Do only this: update your closeout below with unblock: user and waiting or missing naming the exact file path, then stop.{{else}}You changed files or ran commands this turn, but your last reply had no closeout record, so your stop is temporarily held. Do not start new work or push, merge, deploy or message anyone to fill in the record. Do only this: rewrite your last reply with the same conclusion, append a block like the one below, then stop.{{end}}

{{.Form}}

{{template "agents/closeout_rules" .}}{{end}}{{else}}{{if .PendingApprovalFiles}}这一轮你产出或修改的文件包含待批准或待用户决定标记（{{join .PendingApprovalFiles "、"}}），但收尾记录未写明 unblock: user 及包含精确文件路径的 waiting 或 missing，所以暂时没让你停下。不要开始新的工作，也不要为了补记录去推代码、合并、部署或给别人发消息。只做一件事：按下面格式在收尾记录中补齐 unblock: user 与包含精确文件路径的 waiting 或 missing，然后停下。{{else}}这一轮你动过文件或跑过命令，但最后的回复没有收尾记录，所以暂时没让你停下。不要开始新的工作，也不要为了补记录去推代码、合并、部署或给别人发消息。只做一件事：把最后的回复重写一遍（结论照旧），并在末尾加上下面这样一段，然后停下。{{end}}

{{.Form}}

{{template "agents/closeout_rules" .}}{{end}}
