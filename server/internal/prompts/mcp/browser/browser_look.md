Read the page this conversation's browser tab (ego lite on Mac or local Chromium CDP on Linux, tab p1) shows on one of the user's computers: its address, title, an accessibility snapshot (in browser_run, use refs from that call's `page.snapshot()`), and a screenshot. `full` reads the whole page, not just what is on screen. Changes nothing.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "machine id or name"
    },
    "full": {
      "type": "boolean",
      "description": "the whole page, not just the viewport"
    }
  }
}
```
