See one of the user's Macs through Cua Driver: with `app` (a name like "Calculator" or a bundle id), that app's frontmost window as an accessibility tree plus a screenshot; without it, the apps and windows on screen plus a screenshot of the whole display. When an app runs as more than one process (two copies of a browser with their own profiles, say) and nothing tells which one is meant, nothing is read and the result lists each process's window (pid, window_id, title, size): call again with `pid` (that process's window) or `window_id` (that window), asking the user by the titles when unsure. Rows of a window's tree are `[N]`; act on them in computer_run with `element_token` "<snapshot_id>:N" (the snapshot_id is in the result; tokens stay valid in this conversation until the window is read again). A long tree is cut: pass `query` to keep only matching rows. Prefer the accessibility tree (`query` and `element_token`) before pixels; on Cua Driver follow-up reads pass `diff: true` so unchanged screens omit the image (`[visual: unchanged]`) and small edits can return a `dirty_rect` crop. On Cua Driver, pass `zoom_region` for a lossless crop of small text or controls. Only machines the user turned this on for, and only while someone's desktop is unlocked on them. On a machine whose backend is LCU this is one `js` call (`cua.getState()`, or `cua.getApp` then that app's state). If the runtime asks to allow an app, the user answers on the phone or the web; do not assume it was allowed.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "machine id or name"
    },
    "app": {
      "type": "string",
      "description": "app name or bundle id; omit for the whole screen"
    },
    "pid": {
      "type": "integer",
      "description": "that process's window, when the app has several processes"
    },
    "window_id": {
      "type": "integer",
      "description": "that window (from a candidates list or the whole screen's)"
    },
    "query": {
      "type": "string",
      "description": "keep only tree rows containing this (case-insensitive)"
    },
    "screenshot": {
      "type": "boolean",
      "description": "default true; false returns the tree only"
    },
    "diff": {
      "type": "boolean",
      "description": "incremental visual diff: omit image when unchanged or return dirty_rect crop"
    },
    "zoom_region": {
      "type": "object",
      "description": "lossless high-res crop in full-image pixels",
      "required": ["x", "y", "width", "height"],
      "properties": {
        "x": {
          "type": "integer",
          "description": "left pixel offset"
        },
        "y": {
          "type": "integer",
          "description": "top pixel offset"
        },
        "width": {
          "type": "integer",
          "description": "crop width in pixels"
        },
        "height": {
          "type": "integer",
          "description": "crop height in pixels"
        }
      }
    }
  }
}
```
