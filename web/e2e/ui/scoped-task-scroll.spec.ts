import { AT, expect, MAIN_ID, test } from "./fixtures/mock-hub";

const manager = "assistant";
const task = {
  id: "example-task",
  manager,
  title: "Example task",
  phase: "working",
  created_at: AT,
  updated_at: AT,
  agents: [],
  notes: Array.from({ length: 45 }, (_, index) => `Example note ${index + 1}`).join("\n\n"),
};

for (const viewport of [{ width: 1440, height: 900 }, { width: 390, height: 844 }]) {
  test(`a task opened from a conversation can scroll through expanded notes at ${viewport.width}px`, async ({ openApp }) => {
    const page = await openApp({
      path: `/tasks/${task.id}?conversation=${MAIN_ID}`,
      viewport,
      features: ["tasks_contracts_v1"],
      apiOverride: (path) => {
        if (path === "/managers") {
          return { default: manager, managers: [{ id: manager, name: "Persona", online: true, builtin: true, tasks_contracts_v1: true }] };
        }
        if (path === `/tasks/${task.id}`) {
          return { task, criteria: [], decisions: [], gates: [], links: [], rounds: [], handoffs: [] };
        }
      },
    });
    await page.getByTestId("task-notes-toggle").click();
    const lastNote = page.getByText("Example note 45", { exact: true });
    await expect(lastNote).not.toBeInViewport();

    const scroller = page.getByTestId("task-detail-view").locator(".tasks-core-scroll");
    await scroller.hover({ position: { x: 20, y: 100 } });
    await page.mouse.wheel(0, 3000);

    await expect.poll(() => scroller.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
    await expect(lastNote).toBeInViewport({ ratio: 1 });
  });
}
