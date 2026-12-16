// Pure job-state transitions for Claude Desktop. The React component owns the
// refs; keeping the decisions here makes the user-visible busy/error behavior
// testable without a DOM.
export function adoptRunningJob(jobID, statusJob) {
  if (!statusJob?.running || !statusJob.id || statusJob.id === jobID) return jobID;
  return statusJob.id;
}

// Decide what to do when a tracked job is seen again. seenJob records whether
// this component ever observed the tracked job in the status feed.
export function resolveTrackedJob(jobID, statusJob, seenJob) {
  if (!jobID) return { jobID: "", seenJob: false, action: "none" };
  if (statusJob?.id === jobID) {
    if (statusJob.running) return { jobID, seenJob: true, action: "wait" };
    return {
      jobID: "",
      seenJob: false,
      action: statusJob.error
        ? "error"
        : statusJob.kind === "claude-desktop-install"
          ? "start"
          : "refresh",
      error: statusJob.error || "",
    };
  }
  // A different job replaced ours after we observed it. Release the stale
  // id so busy clears; the new job is adopted by adoptRunningJob if it runs.
  if (seenJob && statusJob?.id) {
    return { jobID: "", seenJob: false, action: "refresh" };
  }
  return { jobID, seenJob, action: "none" };
}
