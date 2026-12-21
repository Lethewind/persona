// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "../../ui/atoms";

vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));

import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { showRetryFailure } from "./TaskRows";

describe("retry failure feedback", () => {
  beforeEach(() => vi.mocked(toast).mockClear());

  it("pauses and explains when confirmed permissions can't be verified", () => {
    showRetryFailure(new ApiError(409, "changed", { code: "execution_permission_changed" }));
    expect(toast).toHaveBeenCalledWith(t("assistant-tasks.retry_permission_changed"), "info");
  });

  it("keeps the generic retry error for other failures", () => {
    showRetryFailure(new ApiError(409, "machine offline", {}));
    expect(toast).toHaveBeenCalledWith(t("assistant-tasks.retry_failed", { error: "machine offline" }), "error");
  });
});
