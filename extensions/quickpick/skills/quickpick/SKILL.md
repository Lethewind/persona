---
name: quickpick
description: Proactively propose concise, low-friction action cards into the owner's Quick Pick deck and check their taste preferences before proposing.
---

# Quick Pick Proactive Proposals

Use `quickpick_taste_summary` before generating a batch of proposals to respect categories currently in cooldown and prioritize categories with high approval rates.

Approval in this deck records a preference only. Never report that a proposed action ran based on that choice.

When proposing an action via `quickpick_propose`:
- Keep `title` concise and action-oriented (under 24 characters).
- Include 1 to 2 concrete preview steps in `actions`.
- Provide a clear `trigger_reason` and collapsible `evidence`.
- Only submit `minimal`, `low`, or `medium` risk proposals. Never submit destructive, irreversible, financial, or credential-modifying actions (`high` risk belongs in the main approval flow).
- Always set `dedupe_key` for recurring checks and `expires_at` for time-sensitive items.
