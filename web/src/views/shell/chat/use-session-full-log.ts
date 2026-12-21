import { useCallback, useEffect, useState } from "react";

/**
 * The conversation overflow menu's temporary "Expand full log" escape hatch (#35466).
 *
 * It is intentionally session-local troubleshooting state: it starts off (the default background fold applies),
 * toggles for the current conversation only, and is cleared whenever the active session changes so a reopened or
 * switched-to conversation returns to the product default instead of carrying an expanded log across sessions.
 */
export function useSessionFullLog(sid: string | undefined): { fullLog: boolean; toggleFullLog: () => void } {
  const [fullLog, setFullLog] = useState(false);
  useEffect(() => {
    setFullLog(false);
  }, [sid]);
  const toggleFullLog = useCallback(() => setFullLog((value) => !value), []);
  return { fullLog, toggleFullLog };
}
