Drive the browser (ego lite on Mac, or local Chromium CDP on Linux) on one of the user's computers: `script` is the body of an async JavaScript function with `task` (this conversation's own tab space, kept from one call to the next) and `page` (its tab p1) at hand; `return` a JSON value. The browser is the user's: sites they signed in to are signed in. Page API: `await page.goto(url)`, `page.snapshot()` (accessibility text with this call's `[ref=N]`), `page.click("@N")` / `page.fill("@N", text)` / `page.press("Enter")`, also `text=…` / CSS targets, `page.waitForURL(…)`, `page.waitForSelector(…)`, `page.title()`, `page.url()`, `page.evaluate(fn, arg)` (runs in the page), `page.keyboard.type(text)`, `page.mouse.click(x, y)`; `task.newPage()` for another tab. A screenshot of the page after the script comes back with its result. Use browser_look to read a page first. Do not clear cookies, cache or storage of the whole profile (Network.clearBrowserCookies and the like): it signs the user out everywhere. Never write a password or code into a script: on macOS ego lite, fill it from the user's password manager, `await page.fill("@N", {secret: "op://vault/item/field"})`, with `otp: true` for the current one-time code (find references with onepassword_search / onepassword_item). Write each reference as a string literal; open the sign-in page in an earlier call, then fill and submit in one call (filled fields are emptied when it ends). The user approves it on the phone, and the page must be on one of the item's saved websites; while a call fills, evaluate, cdp, screenshot and key chords are off. Stop and tell the user when a site asks for a sign-in you have no reference for, a captcha or a payment (when `needs_login` and `takeover_screen` come back on Linux, direct the user to that VNC screen). Writes may be confirmed on the phone first, if the user set that. Persona routes downloads into its managed browser downloads directory while `browser_run` stays connected. If a click triggers an asynchronous fetch before the browser starts saving the file, wait inside the same `browser_run` call until the download starts and finishes before returning, or Chromium may fall back to the default Downloads folder after `browser_run` exits. To transfer a file to this conversation's computer, give `browser_fetch_download` the exact filename.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "script"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "machine id or name"
    },
    "script": {
      "type": "string",
      "description": "the body of an async function; task and page are defined; return a JSON value"
    },
    "timeout_ms": {
      "type": "integer",
      "description": "default 60000, max 120000"
    }
  }
}
```
