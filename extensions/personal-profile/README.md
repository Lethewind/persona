# Personal Profile

Personal Profile (个人档案) stores personal records in a single local file (`vault.pv`) encrypted with AES-256-GCM. The vault supports 13 built-in templates and reusable custom types. Older vaults keep their identity records, ad-hoc custom fields and usage profiles. The custom type editor and updated template picker are planned for the next UI release.

Ask which documents, vehicle inspections, insurance policies or memberships expire in the next 30 days. Custom date fields can also opt in. The main page supports one-tap L1/L2 copy and host-verified L3 copy with a 60-second clipboard expiry. The declarative UI v18 page remains available as a fallback.

`personalprofile_lookup` returns L1 text or an L2 summary, such as a salutation, a city and its general postal code, or masked contact details. A single address can include the recipient and phone for `delivery_full`. If you explicitly ask for the full L2 details, `personalprofile_request_plaintext` requires a fresh phone approval. The response enters chat without changing the saved sensitivity. **L3 stays out of chat.**

For edits, `personalprofile_prepare_draft` stages one record in memory. Memberships support chat drafts. Enter vehicle, insurance and reusable custom type records yourself. You can omit the title, let the extension fill a missing city postal code offline, or supply multiple custom entries. Review the masked preview and approve `personalprofile_commit_draft` on your phone to save it.

Persona automatically provisions a key for a new passwordless vault on supported hosts. For manual setup or older hosts, configure `vault_key` in the extension settings as 32 random bytes encoded in 64 hexadecimal digits. Keep an independent backup outside Persona and off the device. Never put the key in chat.

- [Setup, security boundaries and usage](../../docs/extensions/personal-profile.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)
