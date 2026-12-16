// A deleted environment folder must stay replaceable. An unrelated running
// job, or a recorded environment that no longer has a directory, must not
// disable the folder control.

export function storageFormLocked({ submitting, pending, job, location }) {
  if (!location?.directory) return true;
  const storageJob = job?.kind === "storage" || job?.kind === "storage-recovery";
  if (location.missing) return Boolean(submitting) || Boolean(pending) || (storageJob && Boolean(job?.running));
  return Boolean(submitting) || Boolean(pending) || Boolean(job?.running);
}

export function initializationDirectoryLocked({ disabled, value }) {
  if (disabled || !value?.location) return true;
  if (value.location.missing) return false;
  return Boolean(value.location.has_environment);
}
