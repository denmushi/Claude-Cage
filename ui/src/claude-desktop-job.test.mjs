import test from "node:test";
import assert from "node:assert/strict";
import { adoptRunningJob, resolveTrackedJob } from "./claude-desktop-job.mjs";

test("a fast install followed by a fast failing start still shows the start error", () => {
  // Install A is observed and completes; run("start") creates B before the
  // status feed moves off A. seenJob must be reset so B is not discarded.
  let jobID = "A";
  let seenJob = false;

  let next = resolveTrackedJob(jobID, { id: "A", running: true, kind: "claude-desktop-install" }, seenJob);
  seenJob = next.seenJob;
  assert.equal(next.action, "wait");

  next = resolveTrackedJob(jobID, { id: "A", running: false, kind: "claude-desktop-install" }, seenJob);
  seenJob = next.seenJob;
  assert.equal(next.action, "start");
  assert.equal(next.seenJob, false, "starting a new job must reset seenJob");

  // run("start") recorded B while status still shows completed A.
  jobID = "B";
  seenJob = false;
  next = resolveTrackedJob(jobID, { id: "A", running: false, kind: "claude-desktop-install" }, seenJob);
  assert.equal(next.action, "none", "a fresh job must survive a stale status job");
  assert.equal(next.jobID, "B");

  // B fails before the next poll observes it running.
  next = resolveTrackedJob(jobID, { id: "B", running: false, kind: "claude-desktop-start", error: "启动失败" }, seenJob);
  assert.equal(next.action, "error");
  assert.equal(next.error, "启动失败");
  assert.equal(next.jobID, "");
});

test("an observed job replaced by another job releases busy", () => {
  const next = resolveTrackedJob("A", { id: "C", running: true, kind: "other" }, true);
  assert.equal(next.jobID, "");
  assert.equal(next.action, "refresh");
  assert.equal(next.seenJob, false);
});

test("a running job started between polls is adopted with a clean seen flag", () => {
  const adopted = adoptRunningJob("A", { id: "B", running: true, kind: "claude-desktop-start" });
  assert.equal(adopted, "B");
  assert.equal(adoptRunningJob("B", { id: "B", running: true, kind: "claude-desktop-start" }), "B");
  assert.equal(adoptRunningJob("B", null), "B");
});
