Act on one of the user's Macs through Cua Driver, in one call: either `steps` (Cua's run_steps: actions in order, stopping at the first failure) or `script` (Cua's run_script: JavaScript with loops and checks). Apps act in the background without taking focus.
- steps: `[{"click": {"app": "Calculator", "role": "button", "name": "7"}}, {"press_key": {"app": "Calculator", "key": "return"}}]`. Prefer semantic targets (`element_token` from computer_state or role/name without an earlier read) and batch deterministic actions in one `steps` call. Other actions: double_click, right_click, type_text {text}, set_value {value}, hotkey {keys}, scroll, launch_app {name}. Add `observe: {}` to read what changed after the last step. With `observe_diff: true`, any screenshot returned can be a crop or omitted if unchanged.
- script: the body of an async function with one API, `cua`: `const app = await cua.getApp("Calculator"); await app.click({role: "button", name: "7"}); const [d] = await app.query({role: "statictext"}); return d.value;`. Also `cua.launch(name)`, `app.typeText(text, target?)`, `app.pressKey("cmd+s")`, `app.waitFor({…})`, `app.getState()`. Its return value comes back; `timeout_ms` up to 120000.
- A password or code from the user's password manager, never written out: a type_text / set_value step gives `"secret": "op://vault/item/field"` (`"otp": true` for the current one-time code) instead of the text. Name `app` on computer_run and every step's target by role and name only (role textfield; a password goes in only after its field proves to be a password field); no tokens, points, other apps, hotkey or value checks in that call. The user approves it on the phone. Not in a script; a browser page takes browser_run.
- An app with more than one process: pass `pid` (and `window_id`) on computer_run itself and leave `app` out of the steps, which then act in that window; a step's own `app` would have Cua Driver choose the window again. Such an app is never guessed at: a call or script naming it otherwise is refused with its processes' windows (`cua.getApp` cannot tell them apart).
Read first with computer_state when unsure what is on screen, and again (prefer `diff: true` or `zoom_region`) when you need pixels to verify or show the user the result. Writes may be confirmed on the phone first, if the user set that.

Never System Settings or macOS's permission and password prompts: a call that names one or would act in one is refused, and the user does that themselves on the Mac or through the live screen in the Persona app. Only they are off limits: with System Settings open, steps on other apps (by name or element token, keys to a named app) still run, but a point where System Settings is on top, keys with no app while it is in front, and scripts are refused, so prefer element tokens and steps then. Nothing runs while a permission or password prompt is on screen. Name every app a script touches with a literal `cua.getApp("…")` or `cua.launch("…")`; a script that names them otherwise, or names none, is refused. Steps naming no app normally run one at a time. Only a checked sequence on one snapshot can be batched. A refusal for unsafe input must not be retried.

On a machine whose computer-use backend is LCU, `script` runs at top level (with top-level `await`), not inside an `async` function: do not use a top-level `return` (it fails with `Illegal return statement`); end with an expression whose value you want returned, or wrap in `await (async () => { ... return value; })()`. `steps` are translated into LCU JavaScript. Per-app, session, always, and site confirmations are asked on the phone or the web, on the same cards as other computer-use approvals. A refusal is the user's: do not retry or approve it yourself.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "machine id or name"
    },
    "steps": {
      "type": "array",
      "items": {
        "type": "object"
      },
      "description": "Cua run_steps steps"
    },
    "app": {
      "type": "string",
      "description": "default app for steps that name none"
    },
    "pid": {
      "type": "integer",
      "description": "default process for steps that name no app, when the app has several (steps only)"
    },
    "window_id": {
      "type": "integer",
      "description": "default window for steps that name no app (steps only)"
    },
    "observe": {
      "type": "object",
      "description": "after the steps, read what changed in the window (get_window_state options; {} for defaults)"
    },
    "observe_diff": {
      "type": "boolean",
      "description": "compare any observed screenshot to the previous frame (Cua Driver only)"
    },
    "script": {
      "type": "string",
      "description": "Cua run_script JavaScript"
    },
    "timeout_ms": {
      "type": "integer",
      "description": "script wall time, default 30000, max 120000"
    }
  }
}
```
