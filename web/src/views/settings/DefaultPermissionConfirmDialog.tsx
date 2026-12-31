import { t } from "../../i18n";
import { Button, Dialog } from "../../ui/atoms";

/**
 * Second-step confirmation for the legacy "Default permissions for new sessions" row when it is set to Full access.
 * The write only changes the session default mode on a profile without an explicit tier; the hub keeps the guided
 * orchestration and the hard safety boundaries.
 */
export function DefaultPermissionConfirmDialog({
  open,
  busy,
  onCancel,
  onConfirm,
}: {
  open: boolean;
  busy?: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onCancel();
      }}
      title={t("settings-assistantsettings.default_permission_confirm_title")}
      width={480}
      footer={
        <div className="flex flex-wrap items-center justify-end gap-2">
          <Button tone="quiet" disabled={busy} onClick={onCancel}>
            {t("common.cancel")}
          </Button>
          <Button
            tone="primary"
            busy={busy}
            disabled={busy}
            testId="default-permission-confirm-submit"
            onClick={onConfirm}
          >
            {t("settings-assistantsettings.default_permission_confirm_action")}
          </Button>
        </div>
      }
    >
      <div className="space-y-3" data-default-permission-confirm-dialog="">
        <p className="text-meta leading-relaxed text-ink-2">
          {t("settings-assistantsettings.default_permission_confirm_intro")}
        </p>
        <ul className="list-disc space-y-2 rounded-card border border-line bg-inset py-3 pr-3.5 pl-7 text-submeta leading-relaxed text-ink-2">
          <li>{t("settings-assistantsettings.default_permission_confirm_boundary_secrets")}</li>
          <li>{t("settings-assistantsettings.default_permission_confirm_boundary_readonly")}</li>
          <li>{t("settings-assistantsettings.default_permission_confirm_boundary_downgrade")}</li>
        </ul>
      </div>
    </Dialog>
  );
}
