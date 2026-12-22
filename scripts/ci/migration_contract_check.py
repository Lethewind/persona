#!/usr/bin/env python3
"""Fail when a SQL migration introduces destructive / contract DDL that breaks N-1 compatibility.

Blue-green cutover and rolling upgrades run the previous release (N-1) alongside the new schema until
traffic switches cleanly. Every ordinary migration directly under server/internal/db/migrations/{hub,manager} must therefore
be expand-only:

- No DROP TABLE (except temporary tables created in the same migration)
- No TRUNCATE TABLE
- No DROP COLUMN
- No ALTER COLUMN ... TYPE
- No RENAME TABLE or RENAME COLUMN
- No ALTER TABLE ... ADD COLUMN ... NOT NULL without a DEFAULT (GENERATED columns are allowed)
- No ALTER TABLE ... ALTER COLUMN ... SET NOT NULL unless the column already has a DEFAULT or sets one
  in the same migration
- No dropping a PRIMARY KEY constraint
- No narrowing an existing CHECK (col IN (...)) constraint by removing previously allowed values

Gap rules, for every migration not on the base ref (an unshipped migration, whatever its version or timestamp; they
cover forms the rules above do not see), on tables N-1 already has (a table a gap-checked migration creates is exempt):

- No ADD CONSTRAINT ... UNIQUE / FOREIGN KEY / EXCLUDE, and no new CHECK (ALTER TABLE, or ADD COLUMN ... CHECK)
- No CREATE UNIQUE INDEX or CREATE TRIGGER
- No CREATE OR REPLACE FUNCTION/PROCEDURE or DROP FUNCTION/TRIGGER of one an earlier migration created (one no earlier
  migration created is new to N-1, like a new table)
- No DELETE FROM, and no UPDATE of a column the same migration did not add (data backfills)

Five historical migrations that predate this guard are frozen in HISTORICAL_ALLOWLIST and never grow.
Combined with scripts/ci/migration_freeze.py (or --base here), existing migrations cannot be edited or
deleted retroactively.
"""
import argparse
import os
from pathlib import Path
import re
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import migration_freeze  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
SETS = ("hub", "manager")
MIGRATIONS = "server/internal/db/migrations"
VERSION = re.compile(r"^([0-9]+)_")

# Migrations that had shipped when the gap rules were adopted. The gap rules skip them; every other migration is
# gap-checked. The list is a snapshot of the base's files, mirrored in server/internal/db/migration_grandfathered.go
# (Go has no base at test time). check() refuses a listed file the base does not have, so a PR cannot exempt its own
# migration. --write-grandfathered regenerates the Go file from the base; it is never run by a check.
GO_GRANDFATHERED = "server/internal/db/migration_grandfathered.go"
_GO_GRANDFATHERED_LINE = re.compile(r'^\t"((?:hub|manager)/[^"]+\.sql)":\s+true,$', re.MULTILINE)


# Historical migrations predating expand-only enforcement. Never add new entries here.
HISTORICAL_ALLOWLIST = frozenset({
    "hub/0091_phone_tools_device.sql",
    "manager/0471_inbox_json.sql",
    "manager/0551_usage_by_agent.sql",
    "manager/20261126153844_usage_by_dir.sql",
    "manager/20261130121000_todo_topology.sql",
})

TABLE_NAME = r'((?:"[^"]+"|[A-Za-z_][A-Za-z0-9_]*)(?:\.(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_]*))?)'
IDENT_RE = r'("[^"]+"|[A-Za-z_][A-Za-z0-9_$]*)'
TABLE_CONSTRAINT_WORDS = ("constraint", "check", "primary", "unique", "foreign", "exclude", "like")

CREATE_TABLE_RE = re.compile(
    r"^\s*create\s+(?:(temporary|temp|unlogged)\s+)?table\s+(?:if\s+not\s+exists\s+)?" + TABLE_NAME + r"\s*\(",
    re.IGNORECASE,
)
DROP_TABLE_RE = re.compile(
    r"^\s*drop\s+table\s+(?:if\s+exists\s+)?(.*?)(?:\s+(?:cascade|restrict))?\s*$",
    re.IGNORECASE | re.DOTALL,
)
TRUNCATE_RE = re.compile(
    r"^\s*truncate\s+(?:table\s+)?(?:only\s+)?" + TABLE_NAME,
    re.IGNORECASE,
)
ALTER_TABLE_HEAD_RE = re.compile(
    r"^\s*alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?" + TABLE_NAME + r"\s+(.*)$",
    re.IGNORECASE | re.DOTALL,
)
DO_BLOCK_RE = re.compile(r"^\s*do\b", re.IGNORECASE)
CREATE_FUNC_RE = re.compile(r"^\s*create\s+(?:or\s+replace\s+)?(?:function|procedure)\b", re.IGNORECASE)
INLINE_CHECK_RE = re.compile(r"\b(?:constraint\s+" + IDENT_RE + r"\s+)?check\s*\(", re.IGNORECASE)
CHECK_IN_RE = re.compile(
    r"^\s*(?:\(\s*)*" + IDENT_RE + r"\s+in\s*\(([^)]*)\)\s*(?:\)\s*)*$",
    re.IGNORECASE | re.DOTALL,
)
STRING_LITERAL_RE = re.compile(r"'((?:[^']|'')*)'")

# Gap forms: constraints, unique indexes, triggers, function bodies and data backfills that can break an N-1 build on
# an EXISTING table. A table created by a migration the gap rules check is new to N-1 and exempt from them.
RE_CREATE_TRIGGER = re.compile(
    r"^\s*create\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+" + IDENT_RE + r"\s+"
    r".*?\bon\s+(?:only\s+)?" + TABLE_NAME,
    re.IGNORECASE | re.DOTALL,
)
RE_CREATE_UNIQUE_INDEX = re.compile(
    r"^\s*create\s+unique\s+index\s+(?:concurrently\s+)?(?:if\s+not\s+exists\s+)?"
    r"(?:(?:\"[^\"]+\"|[A-Za-z_][A-Za-z0-9_$]*)\s+)?on\s+(?:only\s+)?" + TABLE_NAME,
    re.IGNORECASE,
)
RE_REPLACE_FUNCTION = re.compile(r"^\s*create\s+or\s+replace\s+(?:function|procedure)\b", re.IGNORECASE)
RE_DROP_FUNCTION_OR_TRIGGER = re.compile(r"^\s*drop\s+(?:function|procedure|trigger)\b", re.IGNORECASE)
RE_CREATE_ROUTINE = re.compile(
    r"^\s*create\s+(?:or\s+replace\s+)?(?:function|procedure)\s+" + TABLE_NAME + r"\s*\(", re.IGNORECASE)
RE_DROP_ROUTINES = re.compile(
    r"^\s*drop\s+(?:function|procedure)\s+(?:if\s+exists\s+)?(.*?)(?:\s+(?:cascade|restrict))?\s*$",
    re.IGNORECASE | re.DOTALL,
)
RE_ROUTINE_REF = re.compile(r"^\s*" + TABLE_NAME + r"\s*(?:\(.*\))?\s*$", re.DOTALL)
RE_DROP_TRIGGER = re.compile(
    r"^\s*drop\s+trigger\s+(?:if\s+exists\s+)?" + IDENT_RE + r"\s+on\s+(?:only\s+)?" + TABLE_NAME
    + r"(?:\s+(?:cascade|restrict))?\s*$",
    re.IGNORECASE | re.DOTALL,
)
RE_DELETE_FROM = re.compile(r"^\s*delete\s+from\s+(?:only\s+)?" + TABLE_NAME, re.IGNORECASE)
RE_UPDATE = re.compile(r"^\s*update\s+(?:only\s+)?" + TABLE_NAME + r"\s+set\s+(.*)$", re.IGNORECASE | re.DOTALL)
RE_UPDATE_CLAUSE_END = re.compile(r"\b(?:where|from|returning)\b", re.IGNORECASE)
RE_ASSIGN_COLUMN = re.compile(r"^\s*" + IDENT_RE + r"\s*=", re.DOTALL)


def _ident(token):
    token = token.strip()
    if token.startswith('"') and token.endswith('"'):
        return token[1:-1].replace('""', '"')
    return token.lower()


def _bare(name):
    return _ident(name.split(".")[-1])


def _block_comment_end(text, start):
    """Return the index just past the nested PostgreSQL /* ... */ block comment starting at start."""
    depth, i, n = 1, start + 2, len(text)
    while i < n and depth:
        if text.startswith("/*", i):
            depth += 1
            i += 2
        elif text.startswith("*/", i):
            depth -= 1
            i += 2
        else:
            i += 1
    return i


def _is_escape_string(text, start):
    """Whether the single quote at start opens a PostgreSQL E'...' / e'...' escape string."""
    return (
        start > 0
        and text[start - 1] in ("E", "e")
        and (start == 1 or not (text[start - 2].isalnum() or text[start - 2] in ("_", "$")))
    )


def _quote_end(text, start, quote):
    escape = quote == "'" and _is_escape_string(text, start)
    i, n = start + 1, len(text)
    while i < n:
        c = text[i]
        if escape and c == "\\":
            i += 2
            continue
        if c == quote:
            if i + 1 < n and text[i + 1] == quote:
                i += 2
                continue
            return i + 1
        i += 1
    return n


def _dollar_tag(text, start):
    match = re.match(r"\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$", text[start:])
    return match.group(0) if match else None


def strip_comments(text):
    """Strip SQL -- and nested /* */ comments while preserving quotes and dollar-quoted literals."""
    out, i, n = [], 0, len(text)
    while i < n:
        c = text[i]
        if text.startswith("--", i):
            end = text.find("\n", i)
            i = n if end < 0 else end
        elif text.startswith("/*", i):
            i = _block_comment_end(text, i)
            out.append(" ")
        elif c in ("'", '"'):
            end = _quote_end(text, i, c)
            out.append(text[i:end])
            i = end
        elif c == "$":
            tag = _dollar_tag(text, i)
            if tag:
                end = text.find(tag, i + len(tag))
                end = n if end < 0 else end + len(tag)
                out.append(text[i:end])
                i = end
            else:
                out.append(c)
                i += 1
        else:
            out.append(c)
            i += 1
    return "".join(out)


def blank_quotes(text):
    """Replace single-quoted and dollar-quoted string literals with spaces of equal length."""
    out, i, n = [], 0, len(text)
    while i < n:
        c = text[i]
        if c == '"':
            end = _quote_end(text, i, '"')
            out.append(text[i:end])
            i = end
        elif c == "'":
            end = _quote_end(text, i, "'")
            if _is_escape_string(text, i) and out:
                out[-1] = " "
            out.append(" " * (end - i))
            i = end
        elif c == "$":
            tag = _dollar_tag(text, i)
            if tag:
                end = text.find(tag, i + len(tag))
                end = n if end < 0 else end + len(tag)
                out.append(" " * (end - i))
                i = end
            else:
                out.append(c)
                i += 1
        else:
            out.append(c)
            i += 1
    return "".join(out)


def split_statements(text):
    """Split SQL on top-level semicolons, preserving comments, quotes, and dollar-quoted blocks."""
    statements, current, i, n = [], [], 0, len(text)
    while i < n:
        c = text[i]
        if text.startswith("--", i):
            end = text.find("\n", i)
            end = n if end < 0 else end
            current.append(text[i:end])
            i = end
        elif text.startswith("/*", i):
            end = _block_comment_end(text, i)
            current.append(text[i:end])
            i = end
        elif c in ("'", '"'):
            end = _quote_end(text, i, c)
            current.append(text[i:end])
            i = end
        elif c == "$":
            tag = _dollar_tag(text, i)
            if tag:
                end = text.find(tag, i + len(tag))
                end = n if end < 0 else end + len(tag)
                current.append(text[i:end])
                i = end
            else:
                current.append(c)
                i += 1
        elif c == ";":
            stmt = "".join(current)
            if strip_comments(stmt).strip():
                statements.append(stmt)
            current = []
            i += 1
        else:
            current.append(c)
            i += 1
    tail = "".join(current)
    if strip_comments(tail).strip():
        statements.append(tail)
    return statements


def split_top(text):
    """Split comma-separated clauses at parenthesis depth 0 (comments already stripped)."""
    parts, current, depth, i, n = [], [], 0, 0, len(text)
    while i < n:
        c = text[i]
        if c in ("'", '"'):
            end = _quote_end(text, i, c)
            current.append(text[i:end])
            i = end
            continue
        if c == "$":
            tag = _dollar_tag(text, i)
            if tag:
                end = text.find(tag, i + len(tag))
                end = n if end < 0 else end + len(tag)
                current.append(text[i:end])
                i = end
                continue
        if c == "(":
            depth += 1
        elif c == ")":
            depth -= 1
        if c == "," and depth == 0:
            part = "".join(current).strip()
            if part:
                parts.append(part)
            current = []
        else:
            current.append(c)
        i += 1
    part = "".join(current).strip()
    if part:
        parts.append(part)
    return parts


def matching_paren(text, start):
    depth, i, n = 0, start, len(text)
    while i < n:
        c = text[i]
        if c in ("'", '"'):
            i = _quote_end(text, i, c)
            continue
        if c == "$":
            tag = _dollar_tag(text, i)
            if tag:
                end = text.find(tag, i + len(tag))
                i = n if end < 0 else end + len(tag)
                continue
        if c == "(":
            depth += 1
        elif c == ")":
            depth -= 1
            if depth == 0:
                return i
        i += 1
    return -1


def _extract_dollar_bodies(code):
    """Return all dollar-quoted block interiors found in a DO statement."""
    bodies, i, n = [], 0, len(code)
    while i < n:
        c = code[i]
        if c in ("'", '"'):
            i = _quote_end(code, i, c)
            continue
        if c == "$":
            tag = _dollar_tag(code, i)
            if tag:
                end = code.find(tag, i + len(tag))
                if end >= 0:
                    bodies.append(code[i + len(tag):end])
                    i = end + len(tag)
                    continue
        i += 1
    return bodies


def _strip_plpgsql_wrappers(stmt):
    """Strip leading BEGIN / THEN / ELSE / LOOP keywords so DDL inside a DO block starts cleanly."""
    text = stmt.strip()
    while True:
        match = re.match(
            r"^(?:declare\b.*?\bbegin|begin|else|loop|end\s+if|end\s+loop|end\s+case|exception"
            r"|(?:if|elsif|elseif|case\b.*?\bwhen|when)\b.*?\bthen|(?:for|while)\b.*?\bloop)\s+",
            text,
            re.IGNORECASE | re.DOTALL,
        )
        if not match:
            return text
        text = text[match.end():].strip()


def _parse_check_in(expr):
    """If expr is `col IN ('a', 'b', ...)`, return (col, frozenset({'a', 'b', ...})), else None."""
    cleaned = expr.strip()
    match = CHECK_IN_RE.match(cleaned)
    if not match:
        return None
    col = _ident(match.group(1))
    values = frozenset(m.group(1).replace("''", "'") for m in STRING_LITERAL_RE.finditer(match.group(2)))
    if not values:
        return None
    return col, values


class _TableState:
    def __init__(self, name):
        self.name = name
        self.defaults = {}   # col -> bool (has DEFAULT or GENERATED)
        self.pk_names = {name + "_pkey"}
        self.check_ins = {}  # constraint_name -> (col, frozenset[str])
        self.fresh = False   # created by a migration the gap rules check: N-1 has never seen the table

    def default_check_name(self, col):
        base = "{0}_{1}_check".format(self.name, col)
        name, n = base, 1
        while name in self.check_ins:
            name = "{0}{1}".format(base, n)
            n += 1
        return name


class _ContractChecker:
    def __init__(self):
        self.tables = {}
        # The functions ("routine:<name>") and triggers ("trigger:<table>.<name>") the migrations so far have created.
        # N-1 has only these, so replacing or dropping anything else changes nothing it depends on.
        self.objects = set()

    def _table(self, name):
        table = self.tables.get(name)
        if table is None:
            table = _TableState(name)
            self.tables[name] = table
        return table

    def check_file(self, part, name, sql, gap=True):
        """Check one file. gap: the gap rules apply (the file is not on the base, so it has not shipped)."""
        findings = []
        temp_tables = set()
        set_default_cols = set()
        deferred_set_not_null = []  # (table_name, col_name)
        dropped_checks = {}  # (table_name, cname) -> (col, values)
        dropped_checks_by_col = {}  # (table_name, col) -> values
        added_cols = set()  # (table_name, col) added by ADD COLUMN in this file: an UPDATE may set them

        def add(rule, detail):
            findings.append((part, name, rule, detail))

        def old_table(tname):
            """True when N-1 may already read tname: the gap rules apply and the table is not new in this chain."""
            table = self.tables.get(tname)
            return gap and (table is None or not table.fresh)

        # A function or trigger no earlier migration created is new to N-1, as a table is. Replacing or dropping it in
        # this file (a DROP ... IF EXISTS ahead of its CREATE included) changes nothing N-1 depends on. One an earlier
        # migration created is checked, since that migration may have shipped.
        new_here = set()

        def created(key):
            if key not in self.objects:
                self.objects.add(key)
                new_here.add(key)

        def had_before(key):
            return key in self.objects and key not in new_here

        def drops_old(code):
            """The DROP FUNCTION / PROCEDURE / TRIGGER removes one an earlier migration created, or names one in a
            form this checker cannot read."""
            trigger = RE_DROP_TRIGGER.match(code)
            if trigger:
                return had_before("trigger:{0}.{1}".format(_bare(trigger.group(2)), _ident(trigger.group(1))))
            routines = RE_DROP_ROUTINES.match(code)
            if not routines:
                return True
            for item in split_top(routines.group(1)):
                ref = RE_ROUTINE_REF.match(item)
                if not ref or had_before("routine:" + _bare(ref.group(1))):
                    return True
            return False

        def record_column(table, definition, check_not_null):
            match = re.match(r"^\s*" + IDENT_RE + r"\s+(.*)$", definition, re.DOTALL)
            if not match:
                return
            col, rest = _ident(match.group(1)), match.group(2)
            unquoted = blank_quotes(rest)
            has_default = re.search(r"\bdefault\b", unquoted, re.IGNORECASE) is not None
            has_generated = re.search(r"\bgenerated\s+always\s+as\s*\(", unquoted, re.IGNORECASE) is not None
            has_not_null = re.search(r"\bnot\s+null\b", unquoted, re.IGNORECASE) is not None
            table.defaults[col] = has_default or has_generated
            if check_not_null:
                added_cols.add((table.name, col))
                if gap and not table.fresh and INLINE_CHECK_RE.search(unquoted):
                    add("add_check_constraint",
                        "ALTER TABLE {0} ADD COLUMN {1} with a CHECK can reject N-1 writes".format(table.name, col))
            if check_not_null and has_not_null and not has_default and not has_generated:
                add(
                    "add_not_null_no_default",
                    "ALTER TABLE {0} ADD COLUMN {1} NOT NULL without DEFAULT breaks N-1 inserts".format(
                        table.name, col
                    ),
                )
            for chk in INLINE_CHECK_RE.finditer(unquoted):
                open_idx = chk.end() - 1
                close_idx = matching_paren(rest, open_idx)
                if close_idx > open_idx:
                    parsed = _parse_check_in(rest[open_idx + 1:close_idx])
                    if parsed:
                        cname = _ident(chk.group(1)) if chk.group(1) else table.default_check_name(col)
                        table.check_ins[cname] = parsed

        def handle_statement(raw_stmt):
            code = strip_comments(raw_stmt).strip()
            routine = RE_CREATE_ROUTINE.match(code)
            if routine:
                key = "routine:" + _bare(routine.group(1))
                if gap and RE_REPLACE_FUNCTION.match(code) and had_before(key):
                    add("replace_function", "CREATE OR REPLACE FUNCTION changes behaviour N-1 depends on")
                created(key)
            elif gap and RE_REPLACE_FUNCTION.match(code):
                add("replace_function", "CREATE OR REPLACE FUNCTION changes behaviour N-1 depends on")
            if gap and RE_DROP_FUNCTION_OR_TRIGGER.match(code) and drops_old(code):
                add("drop_function_or_trigger", "DROP FUNCTION / TRIGGER removes behaviour N-1 depends on")
            if not code or CREATE_FUNC_RE.match(code):
                return
            if DO_BLOCK_RE.match(code):
                for body in _extract_dollar_bodies(code):
                    for inner in split_statements(body):
                        cleaned = _strip_plpgsql_wrappers(strip_comments(inner))
                        if cleaned:
                            handle_statement(cleaned)
                return

            create = CREATE_TABLE_RE.match(code)
            if create:
                qualifier = (create.group(1) or "").lower()
                tname = _bare(create.group(2))
                if qualifier in ("temp", "temporary"):
                    temp_tables.add(tname)
                is_new = tname not in self.tables
                table = self._table(tname)
                if gap and is_new:
                    table.fresh = True
                open_idx = code.find("(", create.end() - 1)
                close_idx = matching_paren(code, open_idx) if open_idx >= 0 else -1
                if close_idx > open_idx:
                    for item in split_top(code[open_idx + 1:close_idx]):
                        first = re.match(r"([A-Za-z_]*)", item).group(1).lower()
                        if first in TABLE_CONSTRAINT_WORDS:
                            pk = re.match(r"constraint\s+" + IDENT_RE + r"\s+primary\s+key\b", item, re.IGNORECASE)
                            if pk:
                                table.pk_names.add(_ident(pk.group(1)))
                            chk = re.match(r"(?:constraint\s+" + IDENT_RE + r"\s+)?check\s*\(", item, re.IGNORECASE)
                            if chk:
                                op = chk.end() - 1
                                cl = matching_paren(item, op)
                                if cl > op:
                                    parsed = _parse_check_in(item[op + 1:cl])
                                    if parsed:
                                        cname = _ident(chk.group(1)) if chk.group(1) else table.default_check_name(parsed[0])
                                        table.check_ins[cname] = parsed
                        else:
                            record_column(table, item, check_not_null=False)
                return

            trigger = RE_CREATE_TRIGGER.match(code)
            if trigger:
                created("trigger:{0}.{1}".format(_bare(trigger.group(2)), _ident(trigger.group(1))))
            if trigger and old_table(_bare(trigger.group(2))):
                add("create_trigger", "CREATE TRIGGER on {0} changes writes N-1 makes".format(_bare(trigger.group(2))))
                return
            unique_index = RE_CREATE_UNIQUE_INDEX.match(code)
            if unique_index and old_table(_bare(unique_index.group(1))):
                add("create_unique_index",
                    "CREATE UNIQUE INDEX on {0} can reject N-1 writes".format(_bare(unique_index.group(1))))
                return
            delete = RE_DELETE_FROM.match(code)
            if delete:
                if old_table(_bare(delete.group(1))):
                    add("data_delete", "DELETE FROM {0} removes rows N-1 reads".format(_bare(delete.group(1))))
                return
            update = RE_UPDATE.match(code)
            if update:
                upd_table = _bare(update.group(1))
                clause = update.group(2)
                end = RE_UPDATE_CLAUSE_END.search(blank_quotes(clause))
                if end:
                    clause = clause[:end.start()]
                for part_ in split_top(clause):
                    assign = RE_ASSIGN_COLUMN.match(part_)
                    if not assign:
                        if gap:
                            add("data_update", "UPDATE {0} has an assignment that cannot be checked".format(upd_table))
                        continue
                    col = _ident(assign.group(1))
                    if old_table(upd_table) and (upd_table, col) not in added_cols:
                        add("data_update",
                            "UPDATE {0} SET {1} rewrites a column N-1 reads".format(upd_table, col))
                return

            drop = DROP_TABLE_RE.match(code)
            if drop:
                for raw_target in drop.group(1).split(","):
                    target = raw_target.strip()
                    if not target:
                        continue
                    tname = _bare(target)
                    if tname not in temp_tables:
                        add("drop_table", "DROP TABLE {0} breaks N-1 queries".format(tname))
                    self.tables.pop(tname, None)
                return

            trunc = TRUNCATE_RE.match(code)
            if trunc:
                add("truncate_table", "TRUNCATE {0} destroys live data read by N-1".format(_bare(trunc.group(1))))
                return

            alter = ALTER_TABLE_HEAD_RE.match(code)
            if not alter:
                return
            tname = _bare(alter.group(1))
            table = self._table(tname)
            for action in split_top(alter.group(2)):
                unquoted = blank_quotes(action)
                # RENAME TABLE
                m = re.match(r"^rename\s+to\s+(" + TABLE_NAME + r")\s*$", action, re.IGNORECASE)
                if m:
                    new_name = _bare(m.group(1))
                    add("rename_table", "ALTER TABLE {0} RENAME TO {1} breaks N-1 queries".format(tname, new_name))
                    self.tables.pop(tname, None)
                    table.name = new_name
                    self.tables[new_name] = table
                    tname = new_name
                    continue
                # RENAME CONSTRAINT (allowed, not a column rename)
                m = re.match(r"^rename\s+constraint\s+" + IDENT_RE + r"\s+to\s+" + IDENT_RE + r"\s*$", action, re.IGNORECASE)
                if m:
                    old_c, new_c = _ident(m.group(1)), _ident(m.group(2))
                    if old_c in table.check_ins:
                        table.check_ins[new_c] = table.check_ins.pop(old_c)
                    if old_c in table.pk_names:
                        table.pk_names.discard(old_c)
                        table.pk_names.add(new_c)
                    continue
                # RENAME COLUMN
                m = re.match(r"^rename\s+(?:column\s+)?" + IDENT_RE + r"\s+to\s+" + IDENT_RE + r"\s*$", action, re.IGNORECASE)
                if m:
                    old_col, new_col = _ident(m.group(1)), _ident(m.group(2))
                    add(
                        "rename_column",
                        "ALTER TABLE {0} RENAME COLUMN {1} TO {2} breaks N-1 queries".format(tname, old_col, new_col),
                    )
                    if old_col in table.defaults:
                        table.defaults[new_col] = table.defaults.pop(old_col)
                    continue
                # DROP CONSTRAINT
                m = re.match(r"^drop\s+constraint\s+(?:if\s+exists\s+)?" + IDENT_RE, action, re.IGNORECASE)
                if m:
                    cname = _ident(m.group(1))
                    if cname.endswith("_pkey") or cname in table.pk_names:
                        add(
                            "drop_primary_key",
                            "ALTER TABLE {0} DROP CONSTRAINT {1} changes primary key assumptions for N-1".format(
                                tname, cname
                            ),
                        )
                    prev = table.check_ins.pop(cname, None)
                    if prev is not None:
                        dropped_checks[(tname, cname)] = prev
                        dropped_checks_by_col[(tname, prev[0])] = prev[1]
                    continue
                # DROP COLUMN
                m = re.match(r"^drop\s+(?:column\s+)?(?:if\s+exists\s+)?" + IDENT_RE, action, re.IGNORECASE)
                if m and m.group(1).lower() not in ("constraint", "default"):
                    col = _ident(m.group(1))
                    add("drop_column", "ALTER TABLE {0} DROP COLUMN {1} breaks N-1 queries".format(tname, col))
                    table.defaults.pop(col, None)
                    continue
                # ALTER COLUMN ... TYPE
                m = re.match(
                    r"^alter\s+(?:column\s+)?" + IDENT_RE + r"\s+(?:set\s+data\s+)?type\b",
                    unquoted,
                    re.IGNORECASE,
                )
                if m:
                    col = _ident(m.group(1))
                    add(
                        "alter_column_type",
                        "ALTER TABLE {0} ALTER COLUMN {1} TYPE rewrites column type and breaks N-1".format(tname, col),
                    )
                    continue
                # ALTER COLUMN ... SET DEFAULT
                m = re.match(r"^alter\s+(?:column\s+)?" + IDENT_RE + r"\s+set\s+default\b", unquoted, re.IGNORECASE)
                if m:
                    col = _ident(m.group(1))
                    table.defaults[col] = True
                    set_default_cols.add((tname, col))
                    continue
                # ALTER COLUMN ... DROP DEFAULT
                m = re.match(r"^alter\s+(?:column\s+)?" + IDENT_RE + r"\s+drop\s+default\b", unquoted, re.IGNORECASE)
                if m:
                    col = _ident(m.group(1))
                    table.defaults[col] = False
                    set_default_cols.discard((tname, col))
                    continue
                # ALTER COLUMN ... SET NOT NULL
                m = re.match(r"^alter\s+(?:column\s+)?" + IDENT_RE + r"\s+set\s+not\s+null\b", unquoted, re.IGNORECASE)
                if m:
                    col = _ident(m.group(1))
                    if tname not in temp_tables:
                        deferred_set_not_null.append((tname, col))
                    continue
                # ADD [CONSTRAINT name] CHECK (...)
                m = re.match(r"^add\s+(?:constraint\s+" + IDENT_RE + r"\s+)?check\s*\(", action, re.IGNORECASE)
                if m:
                    replaced_check_in = False
                    op = m.end() - 1
                    cl = matching_paren(action, op)
                    if cl > op:
                        parsed = _parse_check_in(action[op + 1:cl])
                        if parsed:
                            col, new_vals = parsed
                            cname = _ident(m.group(1)) if m.group(1) else table.default_check_name(col)
                            prev_entry = dropped_checks.get((tname, cname))
                            if prev_entry and prev_entry[0] == col:
                                prev_vals = prev_entry[1]
                            else:
                                prev_vals = dropped_checks_by_col.get((tname, col))
                            if prev_vals:
                                replaced_check_in = True
                                removed = sorted(prev_vals - new_vals)
                                if removed:
                                    add(
                                        "narrow_check_constraint",
                                        "ALTER TABLE {0} narrows CHECK on {1} (removed {2}) which breaks N-1 writes".format(
                                            tname, col, ", ".join(repr(v) for v in removed)
                                        ),
                                    )
                            table.check_ins[cname] = (col, new_vals)
                    if old_table(tname) and not replaced_check_in:
                        add("add_check_constraint", "ALTER TABLE {0} ADD CHECK can reject N-1 writes".format(tname))
                    continue
                # ADD CONSTRAINT / PRIMARY KEY / UNIQUE / FOREIGN KEY / EXCLUDE
                m = re.match(r"^add\s+(?:constraint\s+" + IDENT_RE + r"\s+)?primary\s+key\b", action, re.IGNORECASE)
                if m:
                    if m.group(1):
                        table.pk_names.add(_ident(m.group(1)))
                    continue
                if re.match(r"^add\s+(?:constraint|unique|foreign|exclude)\b", unquoted, re.IGNORECASE):
                    if old_table(tname):
                        add("add_constraint_unique_fk_exclude",
                            "ALTER TABLE {0} {1} can reject N-1 writes".format(tname, " ".join(action.split()[:4])))
                    continue
                # ADD [COLUMN] [IF NOT EXISTS] <col def>
                m = re.match(r"^add\s+(?:column\s+)?(?:if\s+not\s+exists\s+)?(.*)$", action, re.IGNORECASE | re.DOTALL)
                if m:
                    record_column(table, m.group(1), check_not_null=True)

        for stmt in split_statements(sql):
            handle_statement(stmt)

        for tname, col in deferred_set_not_null:
            if (tname, col) not in set_default_cols and not self._table(tname).defaults.get(col, False):
                add(
                    "set_not_null_no_default",
                    "ALTER TABLE {0} ALTER COLUMN {1} SET NOT NULL without DEFAULT breaks N-1 inserts".format(
                        tname, col
                    ),
                )

        # A table is new to N-1 only in the migration that creates it. Freshness must not outlive this file: a later
        # migration altering the table is checked as an ALTER of an existing table (it may have shipped by then).
        for table in self.tables.values():
            table.fresh = False

        if "{0}/{1}".format(part, name) in HISTORICAL_ALLOWLIST:
            return []
        return findings


def migration_files(root, part):
    folder = Path(root) / MIGRATIONS / part
    if not folder.is_dir():
        return []
    files = [p for p in folder.iterdir() if p.suffix == ".sql" and VERSION.match(p.name)]
    return sorted(files, key=lambda p: (int(VERSION.match(p.name).group(1)), p.name))


def migration_files(root, part):
    folder = Path(root) / MIGRATIONS / part
    if not folder.is_dir():
        return []
    files = [p for p in folder.iterdir() if p.suffix == ".sql" and VERSION.match(p.name)]
    return sorted(files, key=lambda p: (int(VERSION.match(p.name).group(1)), p.name))


def grandfathered_keys(root=ROOT):
    """The keys ("part/name") the Go mirror lists as shipped. No file means nothing is listed: every migration is checked."""
    path = Path(root) / GO_GRANDFATHERED
    if not path.is_file():
        return frozenset()
    return frozenset(_GO_GRANDFATHERED_LINE.findall(path.read_text(encoding="utf-8")))


def check_sql_files(part, files, shipped=None):
    """Check an ordered list of (filename, sql_text) for one migration part.

    shipped: the keys ("part/name") that have shipped. Every other file gets the gap rules. Defaults to the Go mirror.
    """
    if shipped is None:
        shipped = grandfathered_keys()
    checker = _ContractChecker()
    violations = []
    for name, sql in files:
        gap = "{0}/{1}".format(part, name) not in shipped
        violations.extend(checker.check_file(part, name, sql, gap=gap))
    return violations


def format_violation(part, name, rule, detail):
    return "migration contract: {0}/{1} [{2}]: {3}".format(part, name, rule, detail)


def grandfathered_not_on_base(grandfathered, base_keys):
    """Listed as shipped but absent from the base: such an entry would exempt a new migration from the gap rules."""
    return sorted(set(grandfathered) - set(base_keys))


def write_grandfathered(path, base_keys):
    """Write the Go mirror from base_keys (every migration on the base, as "part/name"). Returns the entry count."""
    keys = sorted(key for key in base_keys if VERSION.match(key.rsplit("/", 1)[1]))
    width = max((len('"{0}":'.format(key)) for key in keys), default=0)
    lines = [
        "// Code generated by scripts/ci/migration_contract_check.py --write-grandfathered; DO NOT EDIT.",
        "",
        "package db",
        "",
        "// migrationGrandfathered lists the migrations that had shipped when the gap rules were adopted. The gap rules",
        "// skip them; any other migration is gap-checked. The base ref must have every listed file",
        "// (scripts/ci/migration_contract_check.py refuses an entry it does not have).",
        "var migrationGrandfathered = map[string]bool{",
    ]
    lines += ["\t{0} true,".format('"{0}":'.format(key).ljust(width)) for key in keys]
    lines += ["}", ""]
    Path(path).write_text("\n".join(lines), encoding="utf-8")
    return len(keys)


def base_tip(root, base=None):
    """The commit at the tip of the base ref (--base, else CI_BASE_SHA, else the default branch)."""
    ref = base or os.environ.get("CI_BASE_SHA") or migration_freeze._default_ref(root)
    if not ref:
        raise migration_freeze.FreezeError(
            "migration contract: no base commit (set CI_BASE_SHA, pass --base, or fetch origin)")
    return migration_freeze._git(
        root, ["rev-parse", "--verify", "--end-of-options", ref + "^{commit}"]).stdout.decode().strip()


def migration_keys_at(root, commit):
    """part/name for ordinary SQL only. Controlled payloads are frozen separately."""
    raw = migration_freeze._git(root, ["ls-tree", "-r", "-z", "--name-only", commit, "--",
                                       *("{0}/{1}".format(MIGRATIONS, part) for part in SETS)]).stdout
    keys = set()
    prefix = MIGRATIONS + "/"
    for path in raw.decode("utf-8", "surrogateescape").split("\0"):
        if migration_freeze.MIGRATION_PATH.match(path) and VERSION.match(path.rsplit("/", 1)[1]):
            keys.add(path[len(prefix):])
    return keys


def check(root=ROOT, base=None):
    """Return formatted violation strings across hub and manager migrations.

    A file is gap-checked unless it has shipped. With base (a commit, from base_tip), shipped is what the base has, and
    the base also gets the edit/delete checks (migration_freeze) and the refusal of listed files the base does not have.
    Without base, shipped is the Go mirror's list.
    """
    root = Path(root)
    base_keys = migration_keys_at(root, base) if base is not None else None
    shipped = base_keys if base_keys is not None else grandfathered_keys(root)
    violations = []
    for part in SETS:
        files = migration_files(root, part)
        for item in check_sql_files(part, [(p.name, p.read_text(encoding="utf-8")) for p in files], shipped=shipped):
            violations.append(format_violation(*item))
    if base is not None:
        _, _, freeze_violations = migration_freeze.check(root, base=base)
        violations.extend(freeze_violations)
        for key in grandfathered_not_on_base(grandfathered_keys(root), base_keys):
            violations.append(
                "migration contract: {0} [grandfathered_not_on_base]: listed as shipped in {1} but not on the base; "
                "only migrations the base already has may be listed".format(key, GO_GRANDFATHERED))
    return violations


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(ROOT), help="repository root (default: this checkout)")
    parser.add_argument("--base", help="base ref (default: CI_BASE_SHA, else origin/HEAD, else origin/main)")
    parser.add_argument("--write-grandfathered", action="store_true",
                        help="regenerate {0} from the base's migrations (a maintainer step, not a check)".format(
                            GO_GRANDFATHERED))
    args = parser.parse_args(argv)
    try:
        base = base_tip(args.root, args.base)
        if args.write_grandfathered:
            count = write_grandfathered(Path(args.root) / GO_GRANDFATHERED, migration_keys_at(args.root, base))
            print("wrote {0} grandfathered migration(s) to {1}".format(count, GO_GRANDFATHERED))
            return 0
        violations = check(args.root, base=base)
    except migration_freeze.FreezeError as error:
        print(error, file=sys.stderr)
        return 2
    if violations:
        print("Violated: " + "\n  ".join(violations), file=sys.stderr)
        print("Fix: Restore shipped files. Use a new expand-only migration compatible with N-1. "
              "Never edit committed SQL.", file=sys.stderr)
        print("Verify: python3 scripts/ci/migration_contract_check.py --base origin/main", file=sys.stderr)
        return 1
    total = sum(len(migration_files(args.root, part)) for part in SETS)
    print("migration contract: {0} migration(s) verified expand-only (grandfathered: {1})".format(
        total, len(grandfathered_keys(args.root))))
    return 0


if __name__ == "__main__":
    sys.exit(main())
