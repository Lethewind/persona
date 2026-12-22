# Household

Household (家庭管家) keeps a home's stock, shopping list, chores and meal plan, and tells you when something runs low, expires or falls due. It shows a page and an overview card in Persona, sends a daily reminder, and gives the assistant tools over the same records. The records are kept in their own space, built on the same ontology kernel as [spaces](../spaces/README.md).

- [Extension guide and configuration](../../docs/extensions/household.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)
- [Assistant skill](skills/household/SKILL.md)

The package contains the `household` program: the 家庭管家 page and the overview card, the daily reminder, and the assistant's fifteen native tools (`contributes.mcp_tools`: six `read` and nine confirmed `write`, requiring Persona hub build `>=202612060546`) over the same data, including the import from a receipt, a photo or a text (a 24-hour draft preview first, written only after the user agrees, and undoable) and today's advice. The standalone `household mcp` CLI subcommand remains available for direct stdio use.
