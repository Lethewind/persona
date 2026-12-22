# Home Assistant

Your own Home Assistant in Persona: areas and devices on the main navigation (with an optional 3D cutaway RoomPlan view and live UI v6 camera snapshots capped within the hub's 4 MB `ui.image` limit), one-tap shortcuts saved as Home Assistant scripts, search, controls and history; assistant tools for the logbook, long-term statistics and energy, automations and scripts, calls by area that skip devices' settings, speaking on a speaker and camera snapshots, whose writes the phone confirms; and watch rules that notify the phone or wake the assistant when something happens at home.

## Localization

- Navigation entry and settings labels ship in Simplified Chinese, English, and Japanese (`l10n/en.json`, `l10n/ja.json`).
- Page UI text (overview, rooms, entity details, activity, automations, search, shortcut forms, dialogs, toasts, and 3D scene descriptions/pin states) follows `r.Locale` in Simplified Chinese and English (falling back to English for other locales, and keeping Simplified Chinese when `Locale` is empty).
- User-defined Home Assistant entity, area, scene, and shortcut names stay verbatim, and assistant tools remain in Chinese.

## References

- [Manifest](persona-extension.json)
- [Extensions guide](../README.md)
