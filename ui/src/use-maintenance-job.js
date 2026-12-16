import { useEffect, useRef, useState } from "react";
import { api } from "./api";

// Only the receipt ID survives navigation. Progress and outcomes always come
// from the controller for the selected connection.
export function useMaintenanceJob(storageKey, currentJob) {
  const [receipt, setReceipt] = useState(() => {
    try {
      const id = sessionStorage.getItem(storageKey);
      return id ? { id, running: true } : null;
    } catch { return null; }
  });
  const [readError, setReadError] = useState("");
  const lastSeen = useRef(null);
  const id = receipt?.id;
  const running = receipt?.running;

  useEffect(() => {
    if (!currentJob?.id || lastSeen.current === currentJob.id) return;
    if (!running || currentJob.id === id) lastSeen.current = currentJob.id;
    if (currentJob.running && currentJob.id !== id && !running) {
      setReadError("");
      setReceipt(currentJob);
    }
  }, [currentJob, id, running]);

  useEffect(() => {
    if (!id || !running) return;
    const controller = new AbortController();
    let timer;
    async function poll() {
      try {
        const next = await api("/agent/jobs/" + encodeURIComponent(id), undefined, "GET", {}, { signal: controller.signal });
        if (controller.signal.aborted) return;
        setReadError("");
        setReceipt(next);
        if (!next.running) return;
      } catch (error) {
        if (controller.signal.aborted) return;
        setReadError(error.message);
        if (error.status === 410) {
          try { sessionStorage.removeItem(storageKey); } catch { /* Session storage may be disabled. */ }
          setReceipt(null);
          return;
        }
      }
      timer = setTimeout(poll, 1000);
    }
    void poll();
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [id, running, storageKey]);

  function accept(job) {
    if (!job?.id) return;
    lastSeen.current = currentJob?.id;
    setReadError("");
    try { sessionStorage.setItem(storageKey, job.id); } catch { /* The live receipt is still available. */ }
    setReceipt(job);
  }

  return { job: receipt || currentJob, readError, accept };
}
