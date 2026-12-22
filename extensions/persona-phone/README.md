# Persona Phone Control (`persona-phone`)

Let the assistant operate a paired Android phone: discover phones over the hub's generic device relay (`device.relay:phone_control`), run multi-step UI tasks planned by a hub model (`model.complete`, accessibility tree first, an on-demand high-resolution screenshot (long edge up to 1440px) when the tree is not enough), and keep payments, biometrics, captchas and verification codes gated on the phone.

- [Extension guide, requirements, tools and safety](../../docs/extensions/persona-phone.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)

The phone side lives in the Persona Android app, not in this package; see the guide's requirements before installing. The shipped [Persona Phone skill](skills/persona-phone/SKILL.md) is runtime assistant input and keeps its original language.
