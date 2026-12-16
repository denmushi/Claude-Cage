import assert from "node:assert/strict";
import test from "node:test";
import { initializationDirectoryLocked, storageFormLocked } from "./storage-controls.mjs";

test("a deleted environment folder keeps the settings control usable during another job", () => {
  const location = { directory: "D:\\Cage\\CageData", missing: true };
  const job = { running: true, kind: "start" };
  assert.equal(storageFormLocked({ submitting: false, pending: null, job, location }), false);
  assert.equal(storageFormLocked({ submitting: true, pending: null, job, location }), true);
  assert.equal(storageFormLocked({
    submitting: false,
    pending: null,
    job: { running: true, kind: "storage" },
    location,
  }), true);
});

test("an existing environment folder still waits for a running job", () => {
  const location = { directory: "/data/cage", missing: false };
  assert.equal(storageFormLocked({
    submitting: false,
    pending: null,
    job: { running: true, kind: "start" },
    location,
  }), true);
  assert.equal(storageFormLocked({ submitting: false, pending: null, job: { running: false }, location }), false);
  assert.equal(storageFormLocked({ submitting: false, pending: null, job: null, location: null }), true);
});

test("first-run storage stays editable after the recorded directory is deleted", () => {
  assert.equal(initializationDirectoryLocked({
    disabled: false,
    value: { location: { has_environment: true, missing: true, directory: "D:\\Cage\\CageData" } },
  }), false);
  assert.equal(initializationDirectoryLocked({
    disabled: false,
    value: { location: { has_environment: true, directory: "D:\\Cage\\CageData" } },
  }), true);
  assert.equal(initializationDirectoryLocked({ disabled: true, value: { location: { missing: true } } }), true);
  assert.equal(initializationDirectoryLocked({ disabled: false, value: null }), true);
});
