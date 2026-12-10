Submit recap & 1 suggestion (replaces prior; verbatim on confirm). `kind`: `reply` user draft (no 【…】; unknowns in `note`; Feishu @ `mentions` `{id,name}`+`@name`; sheet `changes`); `agent` prompt `text` (new: `machine`,`cwd`,`tier`,`model`,`readonly`; reuse: `machine`,`session`); `handoff` (`machine`,`session`,`text`; processing chat; main/leader/linked task); `todo` verb `text`, `due` (`2006-01-02`/RFC3339+tz); `conclusion` (`text`,`outcome` `fyi`|`done`). `handback:true` returns here. Pass `recap` (≤600c), `title` (no chats/people; skip mail/docs/PRs/issues), `summary` (1 line, external ask), `note` (1-2 lines), `links` (≤5 `{title,url}` http(s)), `related`. No `kind`: `follow` (`target_kind`: `counterparty`|`task`|`external_entity`; `task_id` def 72h; `external_ref`,`who`,`next`,`check_at`/`check_in` 30m-14d, def 24h). `reported` `{text,by}`: done action (`agent`|`assistant`, ≤120c, open). `task_link`: `confirm`/`reject` (`task_id`), `rebind` (`to_task_id`, `task_id`). Handed-off: `item`.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "processing_turn": {
      "type": "string"
    },
    "item": {
      "type": "string"
    },
    "kind": {
      "type": "string",
      "enum": ["reply", "agent", "handoff", "conclusion", "todo"]
    },
    "text": {
      "type": "string"
    },
    "note": {
      "type": "string"
    },
    "links": {
      "type": "array",
      "maxItems": 5,
      "items": {
        "type": "object",
        "required": ["url"],
        "properties": {
          "title": {
            "type": "string"
          },
          "url": {
            "type": "string"
          }
        }
      }
    },
    "handback": {
      "type": "boolean"
    },
    "outcome": {
      "type": "string",
      "enum": ["fyi", "done"]
    },
    "recap": {
      "type": "string"
    },
    "reported": {
      "type": "object",
      "required": ["text"],
      "properties": {
        "text": {
          "type": "string"
        },
        "by": {
          "type": "string",
          "enum": ["agent", "assistant"],
          "default": "assistant"
        }
      }
    },
    "title": {
      "type": "string"
    },
    "summary": {
      "type": "string"
    },
    "follow": {
      "type": "object",
      "properties": {
        "target_kind": {
          "type": "string",
          "enum": ["counterparty", "task", "external_entity"]
        },
        "task_id": {
          "type": "string"
        },
        "external_ref": {
          "type": "string"
        },
        "who": {
          "type": "string"
        },
        "next": {
          "type": "string"
        },
        "check_at": {
          "type": "string",
          "format": "date-time"
        },
        "check_in": {
          "type": "string"
        }
      }
    },
    "machine": {
      "type": "string"
    },
    "session": {
      "type": "string"
    },
    "cwd": {
      "type": "string"
    },
    "tier": {
      "type": "string"
    },
    "model": {
      "type": "string"
    },
    "readonly": {
      "type": "boolean"
    },
    "due": {
      "type": "string"
    },
    "related": {
      "type": "array",
      "items": {
        "type": "string"
      }
    },
    "mentions": {
      "type": "array",
      "maxItems": 100,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "name"],
        "properties": {
          "id": {
            "type": "string"
          },
          "name": {
            "type": "string"
          }
        }
      }
    },
    "task_link": {
      "type": "object",
      "required": ["action"],
      "properties": {
        "action": {
          "type": "string",
          "enum": ["confirm", "reject", "rebind"]
        },
        "task_id": {
          "type": "string"
        },
        "to_task_id": {
          "type": "string"
        }
      }
    },
    "changes": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["ref", "field", "value"],
        "properties": {
          "ref": {
            "type": "string"
          },
          "field": {
            "type": "string"
          },
          "value": {
            "type": "string"
          }
        }
      }
    }
  }
}
```
