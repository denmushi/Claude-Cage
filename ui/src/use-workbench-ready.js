import { useEffect, useRef } from "react";
import { native, nativeAvailable } from "./api";

export function useWorkbenchReady(ready) {
  const launchAcknowledged = useRef(false);
  useEffect(() => {
    if (!ready || launchAcknowledged.current || !nativeAvailable()) return;
    // Effects run after the workbench render commits. HTML navigation alone
    // cannot confirm a successful upgrade when session/API startup failed.
    let live = true;
    let timer;
    const acknowledge = () => {
      native("workbenchReady").then((accepted) => {
        if (!live) return;
        if (accepted === true) launchAcknowledged.current = true;
        else timer = setTimeout(acknowledge, 3000);
      }).catch(() => {
        if (live) timer = setTimeout(acknowledge, 3000);
      });
    };
    acknowledge();
    return () => { live = false; clearTimeout(timer); };
  }, [ready]);
}
