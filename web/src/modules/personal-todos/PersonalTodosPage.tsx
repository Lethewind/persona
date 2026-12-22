// Personal To-dos module page (/personal-todos): lightweight everyday checklist, calendar projection,
// Apple Reminders import, right-hand slide-out detail drawer with auto-save, inline checklist,
// and Inbox-style Hand-off bar backed by server-recorded hand-offs and linked Core Tasks.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ModuleUnavailable } from "../../core/ModuleUnavailable";
import type { ModulePageProps } from "../../core/module-host";
import { formatDate, t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { stripBase } from "../../lib/base";
import { useShownManager } from "../../lib/manager-choice";
import { href, navigate, onLinkClick } from "../../lib/router";
import { Button, Dialog, IconButton, Loading, Menu, Pill, cx, toast, useMenu, useNow, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { dayKey, type CalendarMode, type DuePatch } from "../../lib/todo-calendar";
import type { TodoBoardDue } from "../../lib/todo-board-wire";
import { useDueBoundary } from "../../features/tasks/due-groups";
import type { CalendarSlot } from "../../views/TodoCalendar";
import { SearchField } from "../../ui/SearchField";
import { Empty, Field, Segmented, fieldClass, inputClass, textareaClass } from "../../views/assistant/parts";
import {
  PERSONAL_TODO_SECTION_MAX,
  buildDueFields,
  checklistProgress,
  clearPersonalTodoSomeday,
  createPersonalTodo,
  delegatedTaskRoute,
  deletePersonalTodo,
  editPersonalTodo,
  getPersonalTodo,
  importAppleReminders,
  isItemDone,
  isItemOverdue,
  isItemReminding,
  isItemSomeday,
  linkedTaskPhaseTone,
  listPersonalTodosPage,
  markPersonalTodoSomeday,
  parseRemindersImportInput,
  restorePersonalTodo,
  type PersonalCalendarEntry,
  type PersonalTodo,
  type PersonalTodoPriority,
  type ReminderImportResult,
} from "./api";
import { handoffRecordLabel } from "./handoff";
import { InlineTodoQuickAdd } from "./InlineTodoQuickAdd";
import { PersonalCalendarView } from "./PersonalCalendarView";
import { PersonalTodoBoardView } from "./PersonalTodoBoardView";
import { PersonalTodoDrawer } from "./PersonalTodoDrawer";
import { PersonalTodoHandOffToasts } from "./PersonalTodoHandOff";
import {
  buildDueGroups,
  buildListSectionGroups,
  buildSectionColumns,
  dedupeSections,
  isViewMode,
  orderedSectionNames,
  readSavedSections,
  resolveInitialView,
  saveSavedSections,
  saveView,
  validateSectionName,
  type PersonalTodoViewMode,
  matchesPersonalSearch,
  calendarDayAt,
  calendarModeAt,
  saveCalendarMode,
} from "./sections";
import "./personal-todos.css";

type ListFilter = "active" | "someday" | "done";

function formatDueBadge(item: PersonalTodo): string | null {
  if (item.due_at) {
    const ms = Date.parse(item.due_at);
    if (!Number.isNaN(ms)) {
      return formatDate(ms, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
    }
  }
  if (item.due_date) {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(item.due_date);
    if (m) {
      const ms = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])).getTime();
      return `${formatDate(ms, { month: "short", day: "numeric" })} · ${t("personal-todos.badge_all_day")}`;
    }
    return item.due_date;
  }
  return null;
}

function formatShortDateTime(iso: string | null | undefined): string {
  if (!iso) return "";
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return "";
  return formatDate(ms, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
}

export function PersonalTodosPage({ path, manager: routeManager, onToggleSidebar }: ModulePageProps) {
  const shown = useShownManager();
  const manager = routeManager ?? shown;
  const tickNow = useNow(60_000);
  const [loadedAt, setLoadedAt] = useState(() => Date.now());
  const now = Math.max(tickNow, loadedAt);
  const pathSegment = path[0];
  const linkedItemId = pathSegment === "items" ? path[1] : undefined;
  const [view, setView] = useState<PersonalTodoViewMode>(() => resolveInitialView(path));
  // the calendar's level and day (D3): from the address, else the level last used and today
  const calendarMode = calendarModeAt(path);
  const calendarAnchor = calendarDayAt(path);
  const [filter, setFilter] = useState<ListFilter>("active");
  // The search (D2, #24893): kept on this page only, never saved, as the other search fields
  const [query, setQuery] = useState("");
  const [items, setItems] = useState<PersonalTodo[]>([]);
  /** Active by when it is due (#25804), from the read that gave `items`; absent from a module without it. */
  const [due, setDue] = useState<TodoBoardDue | undefined>(undefined);
  const [savedSections, setSavedSections] = useState<string[]>(() => readSavedSections(manager));
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [unavailable, setUnavailable] = useState(false);
  const [refreshSeq, setRefreshSeq] = useState(0);

  // Quick-add composer state
  const [quickTitle, setQuickTitle] = useState("");
  const [quickNotes, setQuickNotes] = useState("");
  const [quickSection, setQuickSection] = useState("");
  const [quickDueDate, setQuickDueDate] = useState("");
  const [quickDueTime, setQuickDueTime] = useState("");
  const [quickRemindAt, setQuickRemindAt] = useState("");
  const [quickPriority, setQuickPriority] = useState<PersonalTodoPriority>("");
  const [showQuickDetails, setShowQuickDetails] = useState(false);
  const [creating, setCreating] = useState(false);
  const quickInputRef = useRef<HTMLInputElement>(null);

  // Drawer & deletion state
  const [selectedId, setSelectedId] = useState<string | null>(linkedItemId ?? null);
  const [fetchedSelected, setFetchedSelected] = useState<PersonalTodo | null>(null);
  const [focusHandoffSeq, setFocusHandoffSeq] = useState(0);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [importOpen, setImportOpen] = useState(false);
  const pageMenu = useMenu();
  const scopeGen = useRef(0);
  const loadSeq = useRef(0);
  const loadAbort = useRef<AbortController | null>(null);
  const moveSeqRef = useRef<Map<string, number>>(new Map());
  const savedSectionsRef = useRef(savedSections);
  savedSectionsRef.current = savedSections;

  useEffect(() => {
    if (isViewMode(pathSegment)) {
      setView(pathSegment);
      saveView(pathSegment);
    }
  }, [pathSegment]);

  const handleChangeView = useCallback((next: PersonalTodoViewMode) => {
    setView(next);
    saveView(next);
    if (typeof location !== "undefined" && stripBase(location.pathname).startsWith("/personal-todos")) {
      navigate(
        {
          name: "module",
          module: "personal-todos",
          base: "personal-todos",
          path: next === "list" ? [] : [next],
          manager: routeManager,
        },
        true,
      );
    }
  }, [routeManager]);

  const updateSavedSections = useCallback(
    (updater: (prev: string[]) => string[]) => {
      setSavedSections((prev) => {
        const next = dedupeSections(updater(prev));
        saveSavedSections(manager, next);
        return next;
      });
    },
    [manager],
  );

  /** Reads the list (and its due buckets) again. `quiet`: no loading state and no error shown, for the read after a
   *  write moved an item between buckets or the module's next due boundary came. */
  const load = useCallback(async (quiet = false) => {
    loadAbort.current?.abort();
    const controller = new AbortController();
    loadAbort.current = controller;
    const seq = ++loadSeq.current;
    if (!quiet) {
      setLoading(true);
      setError("");
      setUnavailable(false);
    }
    try {
      const page = await listPersonalTodosPage(controller.signal, manager);
      if (seq !== loadSeq.current || controller.signal.aborted) return;
      setItems(page.items);
      setDue(page.due);
      setLoadedAt(Date.now());
    } catch (e) {
      if (seq !== loadSeq.current || controller.signal.aborted || quiet) return;
      // A direct visit can reach the collection before the roster arrives.
      if (e instanceof ApiError && e.status === 404 && !e.isJson) setUnavailable(true);
      else setError(errorText(e));
    } finally {
      if (seq === loadSeq.current && !controller.signal.aborted) setLoading(false);
    }
  }, [manager]);

  useEffect(() => {
    setItems([]);
    setDue(undefined);
    setSavedSections(readSavedSections(manager));
    setError("");
    setConfirmDeleteId(null);
    setDeletingId(null);
    setCreating(false);
    setImportOpen(false);
    moveSeqRef.current.clear();
    void load();
    return () => {
      scopeGen.current++;
      loadSeq.current++;
      loadAbort.current?.abort();
      loadAbort.current = null;
    };
  }, [load, manager]);

  useEffect(() => {
    setSelectedId(linkedItemId ?? null);
    setFetchedSelected(null);
  }, [linkedItemId, manager]);

  const bumpRefresh = useCallback(() => {
    setRefreshSeq((n) => n + 1);
  }, []);

  /** The bar's Refresh: the list and the calendar both read again. */
  const refresh = () => {
    void load();
    bumpRefresh();
  };

  // A write that changes where an item is due (its due, done or Someday) reads the list again quietly, so the module
  // buckets it (#25804); several in a row make one read.
  const dueReadTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const readDueAgain = useCallback(() => {
    clearTimeout(dueReadTimer.current);
    dueReadTimer.current = setTimeout(() => void load(true), 400);
  }, [load]);
  useEffect(() => () => clearTimeout(dueReadTimer.current), []);

  const upsertItem = useCallback((updated: PersonalTodo) => {
    let moved = false;
    setItems((prev) => {
      const idx = prev.findIndex((x) => x.id === updated.id);
      if (idx < 0) {
        moved = !updated.schedule_only;
        return updated.schedule_only ? prev : [updated, ...prev];
      }
      const was = prev[idx];
      moved =
        was.due_at !== updated.due_at ||
        was.due_date !== updated.due_date ||
        Boolean(was.done_at) !== Boolean(updated.done_at) ||
        was.someday_until !== updated.someday_until;
      const next = [...prev];
      next[idx] = updated;
      return next;
    });
    setFetchedSelected((cur) => (cur?.id === updated.id ? updated : cur));
    if (moved) readDueAgain();
  }, [readDueAgain]);

  const currentScopeGen = scopeGen.current;

  const selectedItem = useMemo(() => {
    if (!selectedId) return null;
    return items.find((x) => x.id === selectedId) ?? (fetchedSelected?.id === selectedId ? fetchedSelected : null);
  }, [selectedId, items, fetchedSelected]);

  const existingSections = useMemo(
    () => orderedSectionNames(items, savedSections),
    [items, savedSections],
  );

  const counts = useMemo(() => {
    let active = 0;
    let someday = 0;
    let done = 0;
    let scheduled = 0;
    for (const item of items) {
      if (isItemDone(item)) {
        done++;
      } else if (isItemSomeday(item, now)) {
        someday++;
      } else {
        active++;
        if (item.due_at || item.due_date || item.remind_at) scheduled++;
      }
    }
    return { active, someday, done, scheduled };
  }, [items, now]);

  const visibleItems = useMemo(() => {
    return items.filter((item) => {
      if (!matchesPersonalSearch(item, query)) return false;
      if (filter === "done") return isItemDone(item);
      if (filter === "someday") return isItemSomeday(item, now);
      return !isItemDone(item) && !isItemSomeday(item, now);
    });
  }, [items, filter, now, query]);

  // the search field beside the filter: on a phone a row of its own; the same field as the To-dos page's search
  const searchField = (
    <SearchField
      tone="inset"
      value={query}
      onChange={setQuery}
      placeholder={t("personal-todos.search_placeholder")}
      className="w-full sm:w-60"
    />
  );
  // nothing the search found: said in the results' place, with the way back
  const searchMissed = query.trim() !== "" && visibleItems.length === 0 && items.length > 0 ? (
    <div className="rounded-card bg-surface shadow-card" data-testid="personal-todos-search-empty">
      <Empty
        icon="search"
        title={t("personal-todos.search_empty_title", { query: query.trim() })}
        action={<Button size="sm" tone="secondary" onClick={() => setQuery("")}>{t("personal-todos.search_clear")}</Button>}
      />
    </div>
  ) : null;

  const defaultSectionLabel = t("personal-todos.section_default");

  const boardColumns = useMemo(
    () => buildSectionColumns(visibleItems, items, savedSections, defaultSectionLabel),
    [visibleItems, items, savedSections, defaultSectionLabel],
  );

  const listGroups = useMemo(
    () => buildListSectionGroups(visibleItems, existingSections, defaultSectionLabel),
    [visibleItems, existingSections, defaultSectionLabel],
  );

  // Active by when it is due (#25804), the iPhone's sections: the module's buckets as it sends them, nothing bucketed
  // here. A list they leave nothing of stays as it was.
  const dueGroups = useMemo(() => {
    if (filter !== "active" || !due) return null;
    const joined = buildDueGroups(due, visibleItems, query.trim() !== "");
    return joined.groups.length ? joined : null;
  }, [filter, due, visibleItems, query]);
  // Forward due.next_boundary independently of rendered groups so an all-Someday Active list still reloads when a
  // snoozed item wakes up.
  useDueBoundary(due?.next_boundary, readDueAgain);

  const openDrawerFor = useCallback((item: PersonalTodo, focusHandoff = false) => {
    setSelectedId(item.id);
    if (item.schedule_only) setFetchedSelected(item);
    if (focusHandoff) setFocusHandoffSeq((n) => n + 1);
  }, []);

  const closeDrawer = useCallback(() => {
    setSelectedId(null);
    setFetchedSelected(null);
    if (linkedItemId) {
      navigate({
        name: "module",
        module: "personal-todos",
        base: "personal-todos",
        path: view === "list" ? [] : [view],
        manager: routeManager,
      }, true);
    }
  }, [linkedItemId, routeManager, view]);

  const handleCreate = async (e: React.FormEvent) => {
    e.preventDefault();
    const title = quickTitle.trim();
    if (!title || creating) return;
    const gen = scopeGen.current;
    setCreating(true);
    try {
      const due = buildDueFields(quickDueDate, quickDueTime);
      const remindIso = quickRemindAt ? new Date(quickRemindAt).toISOString() : undefined;
      const section = quickSection.trim().slice(0, PERSONAL_TODO_SECTION_MAX);
      const created = await createPersonalTodo({
        title,
        ...(quickNotes.trim() ? { notes: quickNotes.trim() } : {}),
        ...(section ? { section } : {}),
        ...due,
        ...(remindIso ? { remind_at: remindIso } : {}),
        ...(quickPriority ? { priority: quickPriority } : {}),
      }, manager);
      if (scopeGen.current !== gen) return;
      upsertItem(created);
      setQuickTitle("");
      setQuickNotes("");
      setQuickSection("");
      setQuickDueDate("");
      setQuickDueTime("");
      setQuickRemindAt("");
      setQuickPriority("");
      setShowQuickDetails(false);
      setFilter("active");
      bumpRefresh();
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    } finally {
      if (scopeGen.current === gen) setCreating(false);
    }
  };

  const handleToggleDone = async (item: PersonalTodo) => {
    if (item.schedule_only) return;
    const gen = scopeGen.current;
    const nextDone = !isItemDone(item);
    const previous = item;
    // Optimistic local feedback before network round-trip
    upsertItem({ ...item, done_at: nextDone ? new Date().toISOString() : null });
    try {
      const saved = await editPersonalTodo(item.id, { done: nextDone }, manager);
      if (scopeGen.current !== gen) return;
      upsertItem(saved);
      bumpRefresh();
      toast(
        nextDone ? t("personal-todos.completed_toast") : t("personal-todos.reopened_toast"),
        "ok",
        {
          label: t("personal-todos.undo"),
          run: () => {
            if (scopeGen.current !== gen) return;
            void editPersonalTodo(item.id, { done: !nextDone }, manager)
              .then((reverted) => {
                if (scopeGen.current !== gen) return;
                upsertItem(reverted);
                bumpRefresh();
              })
              .catch((e) => {
                if (scopeGen.current === gen) toast(errorText(e), "error");
              });
          },
        },
      );
    } catch (err) {
      if (scopeGen.current !== gen) return;
      upsertItem(previous);
      toast(errorText(err));
    }
  };

  const handleSomedayToggle = async (item: PersonalTodo) => {
    const gen = scopeGen.current;
    const currentlySomeday = isItemSomeday(item, now);
    try {
      const saved = currentlySomeday
        ? await clearPersonalTodoSomeday(item.id, manager)
        : await markPersonalTodoSomeday(item.id, undefined, manager);
      if (scopeGen.current !== gen) return;
      upsertItem(saved);
      bumpRefresh();
      toast(currentlySomeday ? t("personal-todos.someday_cleared_toast") : t("personal-todos.someday_toast"));
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    }
  };

  const handleRestore = async (item: PersonalTodo) => {
    const gen = scopeGen.current;
    try {
      let saved = await restorePersonalTodo(item.id, manager);
      if (scopeGen.current !== gen) return;
      if (isItemSomeday(saved, Date.now())) {
        saved = await clearPersonalTodoSomeday(saved.id, manager);
        if (scopeGen.current !== gen) return;
      }
      if (isItemDone(saved) && !saved.schedule_only) {
        saved = await editPersonalTodo(saved.id, { done: false }, manager);
        if (scopeGen.current !== gen) return;
      }
      upsertItem(saved);
      setFilter("active");
      bumpRefresh();
      toast(t("personal-todos.restored_toast"));
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    }
  };

  const handleDelete = async (item: PersonalTodo) => {
    if (deletingId) return;
    const gen = scopeGen.current;
    setDeletingId(item.id);
    try {
      await deletePersonalTodo(item.id, manager);
      if (scopeGen.current !== gen) return;
      setItems((prev) => prev.filter((x) => x.id !== item.id));
      if (selectedId === item.id) {
        closeDrawer();
      }
      setConfirmDeleteId(null);
      bumpRefresh();
      toast(t("personal-todos.deleted_toast"));
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    } finally {
      if (scopeGen.current === gen) setDeletingId(null);
    }
  };

  const handleSelectCalendarEntry = async (entry: PersonalCalendarEntry) => {
    const existing = items.find((x) => x.id === entry.id);
    if (existing) {
      openDrawerFor(existing);
      return;
    }
    const gen = scopeGen.current;
    try {
      const fetched = await getPersonalTodo(entry.id, undefined, manager);
      if (scopeGen.current !== gen) return;
      setFetchedSelected(fetched);
      setSelectedId(fetched.id);
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    }
  };

  /** A calendar tick: the list's own (optimistic, Undo in its toast); an item the list has not read, through the module. */
  const handleToggleCalendarEntryDone = async (entry: PersonalCalendarEntry, done: boolean) => {
    if (entry.schedule_only) return;
    const existing = items.find((x) => x.id === entry.id);
    if (existing) {
      await handleToggleDone(existing);
      return;
    }
    const gen = scopeGen.current;
    try {
      const saved = await editPersonalTodo(entry.id, { done }, manager);
      if (scopeGen.current !== gen) return;
      upsertItem(saved);
      bumpRefresh();
    } catch (err) {
      if (scopeGen.current === gen) toast(errorText(err));
    }
  };

  /** A to-do dragged to another time or day (D3): its due date through the module, the other one cleared. True once
   *  saved; a failure is said, and the calendar puts it back. */
  const handleMoveCalendarEntry = async (entry: PersonalCalendarEntry, patch: DuePatch): Promise<boolean> => {
    const gen = scopeGen.current;
    try {
      const saved = await editPersonalTodo(entry.id, { due_at: patch.due_at ?? null, due_date: patch.due_date ?? null }, manager);
      if (scopeGen.current !== gen) return false;
      if (items.some((x) => x.id === saved.id)) upsertItem(saved);
      return true;
    } catch (err) {
      if (scopeGen.current === gen) toast(t("personal-todos.move_failed", { error: errorText(err) }), "error");
      return false;
    }
  };

  /** A click on an empty slot: the quick add, due there (its time in a day or a week). */
  const handleAddForCalendarSlot = (slot: CalendarSlot) => {
    handleChangeView("list");
    setFilter("active");
    setQuickDueDate(dayKey(slot.day));
    if (slot.at !== undefined) {
      const at = new Date(slot.at);
      setQuickDueTime(`${String(at.getHours()).padStart(2, "0")}:${String(at.getMinutes()).padStart(2, "0")}`);
    }
    setShowQuickDetails(true);
    requestAnimationFrame(() => quickInputRef.current?.focus());
  };

  /** The calendar's level and day, in the address (/personal-todos/calendar/<mode>/<day>); a new day replaces it. */
  const showCalendarAt = (mode: CalendarMode, day: number, replace = false) => {
    saveCalendarMode(mode);
    navigate({ name: "module", module: "personal-todos", base: "personal-todos", path: ["calendar", mode, dayKey(day)], manager: routeManager }, replace);
  };

  const handleInlineCreate = useCallback(
    async (title: string, section: string): Promise<boolean> => {
      const trimmed = title.trim();
      if (!trimmed) return false;
      const gen = scopeGen.current;
      const sec = section.trim();
      try {
        const created = await createPersonalTodo({
          title: trimmed,
          ...(sec ? { section: sec } : {}),
        }, manager);
        if (scopeGen.current !== gen) return false;
        upsertItem(created);
        setFilter("active");
        bumpRefresh();
        toast(t("personal-todos.board_quick_created_toast", { title: created.title }), "ok", {
          label: t("personal-todos.board_view_details"),
          run: () => openDrawerFor(created, false),
        });
        return true;
      } catch (err) {
        if (scopeGen.current === gen) toast(errorText(err), "error");
        return false;
      }
    },
    [bumpRefresh, manager, openDrawerFor, upsertItem],
  );

  const handleMoveSection = useCallback(
    async (item: PersonalTodo, targetSection: string) => {
      if (item.schedule_only) return;
      const fromSection = item.section?.trim() ?? "";
      const toSection = targetSection.trim();
      if (fromSection === toSection) return;

      const gen = scopeGen.current;
      const seq = (moveSeqRef.current.get(item.id) ?? 0) + 1;
      moveSeqRef.current.set(item.id, seq);

      // Retain the source custom section in local order so emptying a column never makes it vanish mid-drag.
      if (fromSection) {
        updateSavedSections(() => existingSections);
      }

      // Immediate optimistic local update
      const optimistic: PersonalTodo = { ...item, section: toSection || undefined };
      upsertItem(optimistic);

      try {
        const saved = await editPersonalTodo(item.id, { section: toSection }, manager);
        if (scopeGen.current !== gen || moveSeqRef.current.get(item.id) !== seq) return;
        upsertItem(saved);
        toast(
          t("personal-todos.board_moved_toast", { section: toSection || t("personal-todos.section_default") }),
          "ok",
        );
      } catch (err) {
        if (scopeGen.current !== gen || moveSeqRef.current.get(item.id) !== seq) return;
        setItems((prev) =>
          prev.map((x) => (x.id === item.id ? { ...x, section: fromSection || undefined } : x)),
        );
        setFetchedSelected((cur) =>
          cur?.id === item.id ? { ...cur, section: fromSection || undefined } : cur,
        );
        toast(t("personal-todos.board_move_failed", { error: errorText(err) }), "error");
      }
    },
    [existingSections, manager, updateSavedSections, upsertItem],
  );

  const handleCreateSection = useCallback(
    (name: string): boolean => {
      const check = validateSectionName(name, existingSections);
      if (!check.ok) return false;
      updateSavedSections(() => [...existingSections, check.value]);
      return true;
    },
    [existingSections, updateSavedSections],
  );

  const handleRenameSection = useCallback(
    async (oldName: string, newName: string): Promise<boolean> => {
      const check = validateSectionName(newName, existingSections, oldName);
      if (!check.ok) return false;
      const nextName = check.value;
      const gen = scopeGen.current;
      const prevSaved = savedSectionsRef.current;
      const affected = items.filter((it) => (it.section?.trim() ?? "") === oldName && !it.schedule_only);

      // Optimistic in-place rename preserving column position.
      updateSavedSections(() => existingSections.map((s) => (s === oldName ? nextName : s)));
      if (affected.length > 0) {
        const affectedIds = new Set(affected.map((it) => it.id));
        setItems((prev) =>
          prev.map((x) => (affectedIds.has(x.id) ? { ...x, section: nextName } : x)),
        );
        setFetchedSelected((cur) =>
          cur && affectedIds.has(cur.id) ? { ...cur, section: nextName } : cur,
        );
      }

      if (affected.length === 0) {
        toast(t("personal-todos.section_renamed_toast", { name: nextName }), "ok");
        return true;
      }

      const settled = await Promise.allSettled(
        affected.map((it) => editPersonalTodo(it.id, { section: nextName }, manager)),
      );
      if (scopeGen.current !== gen) return false;

      const updatedById = new Map<string, PersonalTodo>();
      const failedIds = new Set<string>();
      let firstError: unknown = null;

      settled.forEach((res, idx) => {
        const orig = affected[idx]!;
        if (res.status === "fulfilled") {
          updatedById.set(orig.id, res.value);
        } else {
          failedIds.add(orig.id);
          if (firstError === null) firstError = res.reason;
        }
      });

      setItems((prev) =>
        prev.map((x) => {
          const saved = updatedById.get(x.id);
          if (saved) return saved;
          if (failedIds.has(x.id)) return { ...x, section: oldName };
          return x;
        }),
      );
      setFetchedSelected((cur) => {
        if (!cur) return cur;
        const saved = updatedById.get(cur.id);
        if (saved) return saved;
        if (failedIds.has(cur.id)) return { ...cur, section: oldName };
        return cur;
      });

      if (failedIds.size === 0) {
        toast(t("personal-todos.section_renamed_toast", { name: nextName }), "ok");
        return true;
      }

      if (updatedById.size === 0) {
        updateSavedSections(() => prevSaved);
      } else {
        // Partial failure: keep both names visible so neither succeeded nor failed items vanish.
        updateSavedSections((cur) => (cur.includes(oldName) ? cur : [...cur, oldName]));
      }
      toast(t("personal-todos.section_rename_failed", { error: errorText(firstError) }), "error");
      return false;
    },
    [existingSections, items, manager, updateSavedSections],
  );

  const handleDeleteEmptySection = useCallback(
    (name: string) => {
      const hasAny = items.some((it) => (it.section?.trim() ?? "") === name);
      if (hasAny) return;
      updateSavedSections((prev) => prev.filter((s) => s !== name));
      toast(t("personal-todos.section_deleted_toast", { name }), "ok");
    },
    [items, updateSavedSections],
  );

  if (unavailable) return <ModuleUnavailable id="personal-todos" title={t("personal-todos.title")} manager={manager} onToggleSidebar={onToggleSidebar} />;

  return (
    <div className="flex h-full min-h-0 flex-col bg-page" data-testid="personal-todos-page">
      {/* one 56 px row like every page's bar (#16462, page-top-bar.lint.test.ts). A phone's bar keeps the Checklist |
          Calendar switch beside the title, as To-dos does (#2029): the count line stays on wider screens, and Import and
          Refresh are under ⋯ there */}
      <header className="flex h-14 shrink-0 items-center gap-1.5 border-b border-line bg-page px-3 sm:gap-2 sm:px-4">
        {onToggleSidebar && (
          <IconButton
            icon="sidebar"
            label={t("app.sidebar")}
            onClick={onToggleSidebar}
            className="lg:hidden"
          />
        )}
        <div className="mr-auto min-w-0">
          <h1 className="truncate text-base font-semibold tracking-tight text-ink">
            {t("personal-todos.title")}
          </h1>
          <p className="truncate text-submeta text-ink-3 max-sm:hidden">
            {t("personal-todos.subtitle", { count: counts.active, open: counts.active, scheduled: counts.scheduled })}
          </p>
        </div>

        <div className="flex shrink-0 items-center gap-1.5 sm:gap-2">
          <Segmented<PersonalTodoViewMode>
            compact
            label={t("personal-todos.view_mode")}
            value={view}
            options={[
              { v: "list", label: t("personal-todos.view_list") },
              { v: "board", label: t("personal-todos.view_board") },
              { v: "calendar", label: t("personal-todos.view_calendar") },
            ]}
            onChange={handleChangeView}
          />
          <Button
            tone="secondary"
            size="sm"
            icon="upload"
            testId="personal-todos-import-btn"
            className="max-sm:hidden"
            onClick={() => setImportOpen(true)}
          >
            {t("personal-todos.import_reminders")}
          </Button>
          <IconButton
            icon="retry"
            label={t("personal-todos.refresh")}
            onClick={refresh}
            className="max-sm:hidden"
          />
          <IconButton
            icon="more"
            label={t("personal-todos.page_more")}
            active={Boolean(pageMenu.anchor)}
            onClick={pageMenu.open}
            className="sm:hidden"
          />
          {pageMenu.anchor && (
            <Menu
              items={[
                { key: "import", label: t("personal-todos.import_reminders"), icon: "upload", onSelect: () => setImportOpen(true) },
                { key: "refresh", label: t("personal-todos.refresh"), icon: "retry", onSelect: refresh },
              ]}
              anchor={pageMenu.anchor}
              onClose={pageMenu.close}
              align="right"
              width={220}
            />
          )}
        </div>
      </header>

      <div className="relative flex min-h-0 flex-1 overflow-hidden">
        <div
          className={cx(
            "flex min-h-0 min-w-0 flex-1 flex-col px-4 py-4 sm:px-6",
            // the board and the calendar scroll inside themselves (the calendar's axis, #27121), the list as a page
            view === "board" || view === "calendar" ? "overflow-hidden" : "overflow-y-auto",
          )}
          onClick={(e) => {
            if (selectedItem && e.target === e.currentTarget) {
              closeDrawer();
            }
          }}
        >
          <div
            className={cx(
              "mx-auto flex w-full flex-1 flex-col gap-4",
              view === "board"
                ? "min-h-0 max-w-none"
                : view === "calendar"
                  ? "min-h-0 max-w-5xl"
                  : "max-w-3xl",
            )}
          >
            {view === "calendar" ? (
              <PersonalCalendarView
                manager={manager}
                refreshSeq={refreshSeq}
                mode={calendarMode}
                anchor={calendarAnchor}
                selectedId={selectedItem?.id}
                onMode={(m, day) => showCalendarAt(m, day ?? calendarAnchor)}
                onAnchor={(day) => showCalendarAt(calendarMode, day, true)}
                onOpen={(entry) => void handleSelectCalendarEntry(entry)}
                onToggleDone={(entry, done) => void handleToggleCalendarEntryDone(entry, done)}
                onMove={handleMoveCalendarEntry}
                onAdd={handleAddForCalendarSlot}
                onShowList={() => handleChangeView("list")}
              />
            ) : view === "board" ? (
              <>
                <div className="flex shrink-0 flex-wrap items-center justify-between gap-2">
                  <Segmented<ListFilter>
                    compact
                    label={t("personal-todos.filter_label")}
                    value={filter}
                    options={[
                      { v: "active", label: `${t("personal-todos.filter_active")} (${counts.active})` },
                      { v: "someday", label: `${t("personal-todos.filter_someday")} (${counts.someday})` },
                      { v: "done", label: `${t("personal-todos.filter_done")} (${counts.done})` },
                    ]}
                    onChange={setFilter}
                  />
                  {searchField}
                </div>

                {error && (
                  <div role="alert" className="flex shrink-0 flex-wrap items-center justify-between gap-2 rounded-card bg-surface px-4 py-3 text-meta text-red shadow-card">
                    <span>{t("personal-todos.load_failed", { error })}</span>
                    <Button size="sm" tone="secondary" icon="retry" onClick={() => void load()}>
                      {t("personal-todos.retry")}
                    </Button>
                  </div>
                )}

                {loading && items.length === 0 ? (
                  <div className="flex flex-1 items-center justify-center rounded-card bg-surface py-12 shadow-card">
                    <Loading />
                  </div>
                ) : searchMissed ? (
                  searchMissed
                ) : (
                  <PersonalTodoBoardView
                    columns={boardColumns}
                    allSections={existingSections}
                    now={now}
                    manager={manager}
                    selectedId={selectedItem?.id ?? null}
                    confirmDeleteId={confirmDeleteId}
                    deletingId={deletingId}
                    onOpenDetails={(item, focusHandoff) => openDrawerFor(item, Boolean(focusHandoff))}
                    onToggleDone={(item) => void handleToggleDone(item)}
                    onSomedayToggle={(item) => void handleSomedayToggle(item)}
                    onRestore={(item) => void handleRestore(item)}
                    onRequestDelete={(id) => setConfirmDeleteId(id)}
                    onCancelDelete={() => setConfirmDeleteId(null)}
                    onConfirmDelete={(item) => void handleDelete(item)}
                    onMoveSection={handleMoveSection}
                    onCreateTodo={handleInlineCreate}
                    onCreateSection={handleCreateSection}
                    onRenameSection={handleRenameSection}
                    onDeleteEmptySection={handleDeleteEmptySection}
                  />
                )}
              </>
            ) : (
              <>
                <form
                  onSubmit={handleCreate}
                  data-testid="personal-todos-quick-add"
                  className="flex flex-col gap-2.5 rounded-card bg-surface p-3.5 shadow-card"
                >
                  <div className="flex items-center gap-2">
                    <input
                      ref={quickInputRef}
                      type="text"
                      value={quickTitle}
                      onChange={(e) => setQuickTitle(e.target.value)}
                      placeholder={t("personal-todos.quick_add_placeholder")}
                      aria-label={t("personal-todos.quick_add_placeholder")}
                      data-testid="personal-todos-title-input"
                      className={cx(inputClass, "flex-1")}
                      disabled={creating}
                    />
                    <Button
                      type="submit"
                      tone="primary"
                      busy={creating}
                      disabled={!quickTitle.trim()}
                      testId="personal-todos-add-submit"
                    >
                      {t("personal-todos.quick_add_submit")}
                    </Button>
                  </div>

                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <button
                      type="button"
                      data-testid="personal-todos-toggle-details"
                      onClick={() => setShowQuickDetails((v) => !v)}
                      aria-expanded={showQuickDetails}
                      className="inline-flex items-center gap-1.5 rounded-control px-2 py-1 text-xs font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink"
                    >
                      <Icon name="calendar" size={13} />
                      <span>{showQuickDetails ? t("personal-todos.quick_add_less") : t("personal-todos.quick_add_more")}</span>
                    </button>
                    {!showQuickDetails && (quickSection || quickDueDate || quickRemindAt || quickPriority || quickNotes) && (
                      <div className="flex flex-wrap items-center gap-1.5">
                        {quickSection && <Pill>{quickSection}</Pill>}
                        {quickDueDate && <Pill>{quickDueTime ? `${quickDueDate} ${quickDueTime}` : quickDueDate}</Pill>}
                        {quickRemindAt && <Pill tone="accent">{formatShortDateTime(new Date(quickRemindAt).toISOString())}</Pill>}
                        {quickPriority === "high" && <Pill tone="orange">{t("personal-todos.priority_high")}</Pill>}
                      </div>
                    )}
                  </div>

                  {showQuickDetails && (
                    <div className="grid grid-cols-1 gap-3 border-t border-line pt-3 sm:grid-cols-2" data-testid="personal-todos-quick-details">
                      <Field label={t("personal-todos.due_date_label")}>
                        <input
                          type="date"
                          value={quickDueDate}
                          onChange={(e) => setQuickDueDate(e.target.value)}
                          data-testid="personal-todos-due-date"
                          className={inputClass}
                        />
                      </Field>
                      <Field label={t("personal-todos.due_time_label")}>
                        <input
                          type="time"
                          value={quickDueTime}
                          onChange={(e) => setQuickDueTime(e.target.value)}
                          disabled={!quickDueDate}
                          data-testid="personal-todos-due-time"
                          className={inputClass}
                        />
                      </Field>
                      <Field label={t("personal-todos.remind_at_label")}>
                        <input
                          type="datetime-local"
                          value={quickRemindAt}
                          onChange={(e) => setQuickRemindAt(e.target.value)}
                          data-testid="personal-todos-remind-at"
                          className={inputClass}
                        />
                      </Field>
                      <Field label={t("personal-todos.priority_label")}>
                        <select
                          value={quickPriority}
                          onChange={(e) => setQuickPriority(e.target.value as PersonalTodoPriority)}
                          data-testid="personal-todos-priority"
                          className={cx(fieldClass, "w-full")}
                        >
                          <option value="">{t("personal-todos.priority_normal")}</option>
                          <option value="high">{t("personal-todos.priority_high")}</option>
                          <option value="low">{t("personal-todos.priority_low")}</option>
                        </select>
                      </Field>
                      <div className="sm:col-span-2">
                        <Field label={t("personal-todos.section_label")}>
                          <input
                            type="text"
                            maxLength={PERSONAL_TODO_SECTION_MAX}
                            value={quickSection}
                            onChange={(e) => setQuickSection(e.target.value)}
                            placeholder={t("personal-todos.section_placeholder")}
                            data-testid="personal-todos-section"
                            className={inputClass}
                          />
                        </Field>
                      </div>
                      <div className="sm:col-span-2">
                        <Field label={t("personal-todos.notes_label")}>
                          <textarea
                            rows={2}
                            value={quickNotes}
                            onChange={(e) => setQuickNotes(e.target.value)}
                            placeholder={t("personal-todos.notes_placeholder")}
                            data-testid="personal-todos-notes"
                            className={textareaClass}
                          />
                        </Field>
                      </div>
                    </div>
                  )}
                </form>

                <div className="flex flex-wrap items-center justify-between gap-2">
                  <Segmented<ListFilter>
                    compact
                    label={t("personal-todos.filter_label")}
                    value={filter}
                    options={[
                      { v: "active", label: `${t("personal-todos.filter_active")} (${counts.active})` },
                      { v: "someday", label: `${t("personal-todos.filter_someday")} (${counts.someday})` },
                      { v: "done", label: `${t("personal-todos.filter_done")} (${counts.done})` },
                    ]}
                    onChange={setFilter}
                  />
                  {searchField}
                </div>

                {error && (
                  <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-card bg-surface px-4 py-3 text-meta text-red shadow-card">
                    <span>{t("personal-todos.load_failed", { error })}</span>
                    <Button size="sm" tone="secondary" icon="retry" onClick={() => void load()}>
                      {t("personal-todos.retry")}
                    </Button>
                  </div>
                )}

                {loading && items.length === 0 ? (
                  <div className="flex items-center justify-center rounded-card bg-surface py-12 shadow-card">
                    <Loading />
                  </div>
                ) : searchMissed ? (
                  searchMissed
                ) : visibleItems.length === 0 ? (
                  <div className="rounded-card bg-surface shadow-card">
                    <Empty
                      icon={filter === "done" ? "check" : filter === "someday" ? "clock" : "checklist"}
                      title={
                        filter === "done"
                          ? t("personal-todos.empty_done_title")
                          : filter === "someday"
                            ? t("personal-todos.empty_someday_title")
                            : t("personal-todos.empty_active_title")
                      }
                    >
                      {filter === "done"
                        ? t("personal-todos.empty_done_body")
                        : filter === "someday"
                          ? t("personal-todos.empty_someday_body")
                          : t("personal-todos.empty_active_body")}
                    </Empty>
                  </div>
                ) : dueGroups ? (
                  <div className="flex flex-col gap-3.5" data-testid="personal-todos-list">
                    {dueGroups.groups.map((group) => (
                      <section key={group.key} data-testid="personal-todos-due-section" data-due={group.key} className="flex flex-col gap-1.5">
                        <div className="flex items-center gap-1.5 px-1">
                          <h2 className={cx("truncate text-label font-semibold", group.key === "overdue" ? "text-red" : "text-ink-2")}>
                            {t(`personal-todos.due_group_${group.key}`)}
                          </h2>
                          <span className={cx("text-submeta tabular-nums", group.key === "overdue" ? "text-red" : "text-ink-3")}>
                            {group.count}
                          </span>
                        </div>
                        <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
                          {group.items.map((item) => (
                            <PersonalTodoRow
                              key={item.id}
                              item={item}
                              overdue={group.key === "overdue"}
                              now={now}
                              manager={manager}
                              selected={selectedItem?.id === item.id}
                              confirmingDelete={confirmDeleteId === item.id}
                              deleting={deletingId === item.id}
                              onToggleDone={() => void handleToggleDone(item)}
                              onOpenDetails={() => openDrawerFor(item, false)}
                              onOpenHandOff={() => openDrawerFor(item, true)}
                              onSomedayToggle={() => void handleSomedayToggle(item)}
                              onRestore={() => void handleRestore(item)}
                              onRequestDelete={() => setConfirmDeleteId(item.id)}
                              onCancelDelete={() => setConfirmDeleteId(null)}
                              onConfirmDelete={() => void handleDelete(item)}
                            />
                          ))}
                        </div>
                      </section>
                    ))}
                    {dueGroups.rest.length > 0 && (
                      <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card" data-testid="personal-todos-due-rest">
                        {dueGroups.rest.map((item) => (
                          <PersonalTodoRow
                            key={item.id}
                            item={item}
                            now={now}
                            manager={manager}
                            selected={selectedItem?.id === item.id}
                            confirmingDelete={confirmDeleteId === item.id}
                            deleting={deletingId === item.id}
                            onToggleDone={() => void handleToggleDone(item)}
                            onOpenDetails={() => openDrawerFor(item, false)}
                            onOpenHandOff={() => openDrawerFor(item, true)}
                            onSomedayToggle={() => void handleSomedayToggle(item)}
                            onRestore={() => void handleRestore(item)}
                            onRequestDelete={() => setConfirmDeleteId(item.id)}
                            onCancelDelete={() => setConfirmDeleteId(null)}
                            onConfirmDelete={() => void handleDelete(item)}
                          />
                        ))}
                      </div>
                    )}
                  </div>
                ) : listGroups ? (
                  <div className="flex flex-col gap-3.5" data-testid="personal-todos-list">
                    {listGroups.map((group) => (
                      <section
                        key={group.key}
                        data-testid="personal-todos-list-section"
                        data-section={group.section}
                        className="flex flex-col gap-1.5"
                      >
                        <div
                          data-testid="personal-todos-list-section-header"
                          className="flex items-center gap-1.5 px-1"
                        >
                          <Icon
                            name={group.isDefault ? "inbox" : "tag"}
                            size={12}
                            stroke={2}
                            className="shrink-0 text-ink-3"
                          />
                          <h2 className="truncate text-label font-semibold text-ink-2">
                            {group.label}
                          </h2>
                          <span className="text-submeta text-ink-3 tabular-nums">
                            {group.items.length}
                          </span>
                        </div>
                        <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
                          {group.items.map((item) => (
                            <PersonalTodoRow
                              key={item.id}
                              item={item}
                              now={now}
                              manager={manager}
                              selected={selectedItem?.id === item.id}
                              confirmingDelete={confirmDeleteId === item.id}
                              deleting={deletingId === item.id}
                              onToggleDone={() => void handleToggleDone(item)}
                              onOpenDetails={() => openDrawerFor(item, false)}
                              onOpenHandOff={() => openDrawerFor(item, true)}
                              onSomedayToggle={() => void handleSomedayToggle(item)}
                              onRestore={() => void handleRestore(item)}
                              onRequestDelete={() => setConfirmDeleteId(item.id)}
                              onCancelDelete={() => setConfirmDeleteId(null)}
                              onConfirmDelete={() => void handleDelete(item)}
                            />
                          ))}
                          {filter === "active" && (
                            <div className="px-3 py-1.5">
                              <InlineTodoQuickAdd
                                section={group.section}
                                sectionLabel={group.label}
                                variant="list"
                                testIdPrefix="list-section"
                                onCreate={handleInlineCreate}
                              />
                            </div>
                          )}
                        </div>
                      </section>
                    ))}
                  </div>
                ) : (
                  <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card" data-testid="personal-todos-list">
                    {visibleItems.map((item) => (
                      <PersonalTodoRow
                        key={item.id}
                        item={item}
                        now={now}
                        manager={manager}
                        selected={selectedItem?.id === item.id}
                        confirmingDelete={confirmDeleteId === item.id}
                        deleting={deletingId === item.id}
                        onToggleDone={() => void handleToggleDone(item)}
                        onOpenDetails={() => openDrawerFor(item, false)}
                        onOpenHandOff={() => openDrawerFor(item, true)}
                        onSomedayToggle={() => void handleSomedayToggle(item)}
                        onRestore={() => void handleRestore(item)}
                        onRequestDelete={() => setConfirmDeleteId(item.id)}
                        onCancelDelete={() => setConfirmDeleteId(null)}
                        onConfirmDelete={() => void handleDelete(item)}
                      />
                    ))}
                  </div>
                )}
              </>
            )}
          </div>
        </div>

        {selectedItem && (
          <PersonalTodoDrawer
            item={selectedItem}
            now={now}
            manager={manager}
            existingSections={existingSections}
            focusHandoffSeq={focusHandoffSeq}
            onClose={closeDrawer}
            onItemChange={(updated, opts) => {
              if (scopeGen.current !== currentScopeGen) return;
              upsertItem(updated);
              if (opts?.refreshCalendar) bumpRefresh();
            }}
            onToggleDone={(it) => void handleToggleDone(it)}
            onDelete={(it) => void handleDelete(it)}
            deleting={deletingId === selectedItem.id}
          />
        )}
      </div>

      <PersonalTodoHandOffToasts />

      {importOpen && (
        <ImportRemindersDialog
          manager={manager}
          onClose={() => setImportOpen(false)}
          onImported={() => {
            void load();
            bumpRefresh();
          }}
        />
      )}
    </div>
  );
}

function PersonalTodoRow({
  item,
  now,
  overdue: overdueBucket,
  manager,
  selected,
  confirmingDelete,
  deleting,
  onToggleDone,
  onOpenDetails,
  onOpenHandOff,
  onSomedayToggle,
  onRestore,
  onRequestDelete,
  onCancelDelete,
  onConfirmDelete,
}: {
  item: PersonalTodo;
  now: number;
  /** In the module's overdue bucket (#25804); undefined without the module's buckets, which reads its own due. */
  overdue?: boolean;
  manager: string;
  selected: boolean;
  confirmingDelete: boolean;
  deleting: boolean;
  onToggleDone: () => void;
  onOpenDetails: () => void;
  onOpenHandOff: () => void;
  onSomedayToggle: () => void;
  onRestore: () => void;
  onRequestDelete: () => void;
  onCancelDelete: () => void;
  onConfirmDelete: () => void;
}) {
  const menu = useMenu();
  const done = isItemDone(item);
  const someday = isItemSomeday(item, now);
  const overdue = overdueBucket ?? isItemOverdue(item, now);
  const reminding = isItemReminding(item);
  const dueText = formatDueBadge(item);
  const progress = checklistProgress(item.checklist);
  const linkedTasks = item.linked_tasks ?? [];
  const handoffs = item.handoffs ?? [];
  const primaryTask = linkedTasks[0];
  const primaryTaskRoute = primaryTask ? delegatedTaskRoute(primaryTask.id, manager) : null;
  // Hub appends new hand-offs at the end (oldest first, newest last).
  const latestHandoff = handoffs[handoffs.length - 1];

  const menuItems: MenuItem[] = [
    { key: "edit", label: t("personal-todos.edit"), icon: "pencil", onSelect: onOpenDetails },
    ...(!done && !item.schedule_only
      ? [{ key: "handoff", label: t("personal-todos.handoff_open"), icon: "spark" as const, onSelect: onOpenHandOff }]
      : []),
    ...(!done
      ? [
          {
            key: "someday",
            label: someday ? t("personal-todos.move_to_active") : t("personal-todos.someday"),
            icon: "clock" as const,
            onSelect: onSomedayToggle,
          },
        ]
      : []),
    ...((done && !item.schedule_only) || someday
      ? [{ key: "restore", label: t("personal-todos.restore"), icon: "undo" as const, onSelect: onRestore }]
      : []),
    ...(!item.schedule_only
      ? [{ key: "delete", label: t("personal-todos.delete"), icon: "trash" as const, danger: true, divider: true, onSelect: onRequestDelete }]
      : []),
  ];

  const hasMeta = Boolean(
    item.section ||
      progress ||
      dueText ||
      item.remind_at ||
      item.reminded_at ||
      someday ||
      (item.restored_at && !done && !someday) ||
      primaryTask ||
      latestHandoff,
  );

  return (
    <div
      data-testid="personal-todo-row"
      data-item-id={item.id}
      data-selected={selected || undefined}
      onClick={(e) => {
        if ((e.target as HTMLElement).closest("button, a, input, textarea, select")) return;
        onOpenDetails();
      }}
      className={cx(
        "flex cursor-pointer flex-col gap-2 px-4 py-3 transition-colors",
        selected ? "personal-todo-row-selected" : "personal-todo-row-idle",
      )}
    >
      <div className="flex items-start gap-3">
        <button
          type="button"
          role="checkbox"
          aria-checked={done}
          aria-label={done ? t("personal-todos.reopen_label", { title: item.title }) : t("personal-todos.complete_label", { title: item.title })}
          disabled={item.schedule_only}
          data-testid="personal-todo-checkbox"
          onClick={onToggleDone}
          className={cx(
            "touch-hit mt-0.5 flex size-5 shrink-0 items-center justify-center rounded-full border-[1.5px] transition-colors disabled:opacity-40",
            done
              ? "border-ink-3 bg-ink-3 text-surface"
              : overdue
                ? "border-red hover:bg-hover"
                : "border-line-strong hover:border-accent-ink",
          )}
        >
          {done && <Icon name="check" size={11} stroke={3} />}
        </button>

        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <button
              type="button"
              onClick={onOpenDetails}
              className={cx(
                "min-w-0 text-left text-sm font-medium hover:underline",
                done ? "text-ink-3 line-through" : "text-ink",
              )}
            >
              {item.title}
            </button>
            {item.priority === "high" && !done && (
              <Pill tone="orange">{t("personal-todos.priority_high")}</Pill>
            )}
            {item.priority === "low" && !done && (
              <Pill>{t("personal-todos.priority_low")}</Pill>
            )}
            {item.schedule_only && <Pill>{t("personal-todos.schedule_only_badge")}</Pill>}
          </div>

          {item.notes && (
            <p className="mt-0.5 line-clamp-2 text-meta leading-relaxed text-ink-2">
              {item.notes}
            </p>
          )}

          {hasMeta && (
            <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-submeta">
              {item.section && (
                <span
                  data-testid="personal-todo-section-badge"
                  className="inline-flex items-center gap-1 rounded-chip bg-field px-1.5 py-0.5 font-medium text-ink-2"
                >
                  <Icon name="tag" size={10} className="shrink-0 text-ink-3" />
                  <span className="max-w-32 truncate">{item.section}</span>
                </span>
              )}
              {progress && (
                <span
                  data-testid="personal-todo-checklist-badge"
                  className={cx(
                    "inline-flex items-center gap-1 rounded-chip px-1.5 py-0.5 font-medium tabular-nums",
                    progress.done === progress.total
                      ? "bg-green-tint text-green"
                      : "bg-field text-ink-2",
                  )}
                >
                  <Icon name="check" size={10} stroke={2.6} className="shrink-0" />
                  <span>
                    {progress.done}/{progress.total}
                  </span>
                </span>
              )}
              {dueText && (
                <span className={cx("inline-flex items-center gap-1 rounded-chip px-1.5 py-0.5 tabular-nums", overdue ? "bg-inset text-red" : "bg-field text-ink-2")}>
                  <Icon name="calendar" size={11} />
                  <span>{dueText}</span>
                  {overdue && <span className="font-medium">· {t("personal-todos.badge_overdue")}</span>}
                </span>
              )}
              {reminding && item.remind_at && (
                <span className="inline-flex items-center gap-1 rounded-chip bg-field px-1.5 py-0.5 text-accent-ink tabular-nums">
                  <Icon name="bell" size={11} />
                  <span>{t("personal-todos.badge_reminder", { when: formatShortDateTime(item.remind_at) })}</span>
                </span>
              )}
              {!reminding && item.reminded_at && (
                <span className="inline-flex items-center gap-1 rounded-chip bg-field px-1.5 py-0.5 text-ink-3">
                  <Icon name="bell" size={11} />
                  <span>{t("personal-todos.badge_reminded")}</span>
                </span>
              )}
              {someday && <Pill>{t("personal-todos.badge_someday")}</Pill>}
              {item.restored_at && !done && !someday && <Pill tone="green">{t("personal-todos.badge_restored")}</Pill>}

              {primaryTask && primaryTaskRoute && (
                <a
                  href={href(primaryTaskRoute)}
                  data-testid="personal-todo-linked-task"
                  data-task-id={primaryTask.id}
                  onClick={(e) => onLinkClick(e, primaryTaskRoute)}
                  className="personal-todo-chip-cap inline-flex items-center gap-1.5 rounded-chip bg-inset px-2 py-0.5 font-medium text-ink shadow-hairline transition-colors hover:bg-hover-2"
                >
                  <span
                    className="personal-todo-phase-dot"
                    data-tone={linkedTaskPhaseTone(primaryTask.phase)}
                    aria-hidden
                  />
                  <span className="min-w-0 truncate">{primaryTask.title}</span>
                  {linkedTasks.length > 1 && (
                    <span className="shrink-0 text-ink-3">
                      {t("personal-todos.linked_tasks_more", { count: linkedTasks.length - 1 })}
                    </span>
                  )}
                  <Icon name="arrowUpRight" size={10} className="shrink-0 text-ink-3" />
                </a>
              )}

              {latestHandoff && (
                <button
                  type="button"
                  data-testid="personal-todo-handoff-badge"
                  title={handoffs.length > 1 ? t("personal-todos.handoff_badge_other", { count: handoffs.length }) : undefined}
                  onClick={onOpenDetails}
                  className="personal-todo-chip-cap inline-flex items-center gap-1 rounded-chip bg-ai-tint px-1.5 py-0.5 font-medium text-ai transition-opacity hover:opacity-85"
                >
                  <Icon name="spark" size={10} className="shrink-0" />
                  <span className="min-w-0 truncate">
                    {t("personal-todos.handoff_badge_one", { target: handoffRecordLabel(latestHandoff) })}
                  </span>
                  {handoffs.length > 1 && (
                    <span className="shrink-0 opacity-75">
                      {t("personal-todos.linked_tasks_more", { count: handoffs.length - 1 })}
                    </span>
                  )}
                </button>
              )}
            </div>
          )}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          {!done && !item.schedule_only && (
            <button
              type="button"
              data-testid="personal-todo-open-handoff"
              aria-label={t("personal-todos.handoff_open_label", { title: item.title })}
              title={t("personal-todos.handoff_open")}
              onClick={onOpenHandOff}
              className="touch-hit inline-flex h-7 items-center gap-1 rounded-control px-2 text-label font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ai"
            >
              <Icon name="spark" size={12} className="shrink-0" />
              <span className="max-sm:hidden">{t("personal-todos.handoff_open")}</span>
            </button>
          )}
          <IconButton
            icon="more"
            label={t("personal-todos.more_actions", { title: item.title })}
            active={Boolean(menu.anchor)}
            onClick={menu.open}
          />
          {menu.anchor && <Menu items={menuItems} anchor={menu.anchor} onClose={menu.close} align="right" width={200} />}
        </div>
      </div>

      {confirmingDelete && (
        <div
          data-testid="personal-todo-delete-confirm"
          className="ml-8 flex flex-wrap items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 shadow-hairline"
        >
          <span className="min-w-0 text-meta text-ink">
            {t("personal-todos.delete_confirm", { title: item.title })}
          </span>
          <div className="flex shrink-0 items-center gap-1.5">
            <Button size="sm" tone="quiet" disabled={deleting} onClick={onCancelDelete}>
              {t("personal-todos.cancel")}
            </Button>
            <Button size="sm" tone="danger" busy={deleting} testId="personal-todo-delete-confirm-btn" onClick={onConfirmDelete}>
              {t("personal-todos.delete")}
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}

function ImportRemindersDialog({
  manager,
  onClose,
  onImported,
}: {
  manager: string;
  onClose: () => void;
  onImported: () => void;
}) {
  const [raw, setRaw] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<ReminderImportResult | null>(null);
  const fileRef = useRef<HTMLInputElement>(null);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const handleFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;
    try {
      const text = await file.text();
      if (!mounted.current) return;
      setRaw(text);
      setError("");
      setResult(null);
    } catch (err) {
      if (mounted.current) setError(errorText(err));
    }
  };

  const submit = async () => {
    const parsed = parseRemindersImportInput(raw);
    if (parsed.error === "empty") {
      setError(t("personal-todos.import_empty_error"));
      return;
    }
    if (parsed.error === "invalid") {
      setError(t("personal-todos.import_invalid_error"));
      return;
    }
    setBusy(true);
    setError("");
    try {
      const res = await importAppleReminders(parsed.items, manager);
      if (!mounted.current) return;
      setResult(res);
      onImported();
    } catch (err) {
      if (mounted.current) setError(errorText(err));
    } finally {
      if (mounted.current) setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={onClose}
      title={t("personal-todos.import_title")}
      width={520}
      footer={
        <div className="flex justify-end gap-2">
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("personal-todos.cancel")}
          </Button>
          <Button
            tone="primary"
            busy={busy}
            disabled={!raw.trim()}
            testId="personal-todos-import-submit"
            onClick={() => void submit()}
          >
            {t("personal-todos.import_submit")}
          </Button>
        </div>
      }
    >
      <div className="flex flex-col gap-3">
        <p className="text-meta leading-relaxed text-ink-2">
          {t("personal-todos.import_intro")}
        </p>

        <div className="flex items-center gap-2">
          <input
            ref={fileRef}
            type="file"
            accept=".json,application/json,text/plain"
            onChange={(e) => void handleFile(e)}
            className="hidden"
          />
          <Button
            tone="secondary"
            size="sm"
            icon="upload"
            onClick={() => fileRef.current?.click()}
          >
            {t("personal-todos.import_file_label")}
          </Button>
        </div>

        <Field label={t("personal-todos.import_input_label")}>
          <textarea
            rows={5}
            value={raw}
            onChange={(e) => {
              setRaw(e.target.value);
              setError("");
            }}
            placeholder={t("personal-todos.import_placeholder")}
            data-testid="personal-todos-import-input"
            className={cx(textareaClass, "font-mono text-xs")}
          />
        </Field>

        {error && (
          <p role="alert" data-testid="personal-todos-import-error" className="text-meta text-red">
            {error}
          </p>
        )}

        {result && (
          <div
            data-testid="personal-todos-import-result"
            className="flex flex-col gap-2 rounded-control bg-inset p-3 shadow-hairline"
          >
            <div className="text-meta font-medium text-ink">
              {t("personal-todos.import_result_title")}
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              <Pill tone="green">{t("personal-todos.import_created", { count: result.created })}</Pill>
              <Pill tone="accent">{t("personal-todos.import_updated", { count: result.updated })}</Pill>
              <Pill>{t("personal-todos.import_unchanged", { count: result.unchanged })}</Pill>
              <Pill tone="orange">{t("personal-todos.import_skipped", { count: result.skipped })}</Pill>
            </div>
          </div>
        )}
      </div>
    </Dialog>
  );
}
