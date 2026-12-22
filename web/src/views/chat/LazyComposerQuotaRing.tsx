import { useEffect, useState, type ComponentProps } from "react";
import { reportBoundary } from "../../lib/error-hook";
import { isChunkError } from "../PageBoundary";
import { lazyPage } from "../../lib/lazy-page";

const Ring = lazyPage(() => import("./ComposerQuotaRing").then((m) => m.ComposerQuotaRing));

export function LazyComposerQuotaRing(props: ComponentProps<typeof Ring>) {
  // Keep composer and scroll updates synchronous while the quota chunk loads.
  const [ready, setReady] = useState(Ring.ready);
  useEffect(() => {
    if (ready) return;
    let live = true;
    Ring.preload().then(
      () => live && setReady(true),
      (error: unknown) => reportBoundary(error, "composer_quota", isChunkError(error)),
    );
    return () => {
      live = false;
    };
  }, [ready]);
  return ready ? <Ring {...props} /> : <span aria-hidden="true" className="h-7 w-16 shrink-0" />;
}
