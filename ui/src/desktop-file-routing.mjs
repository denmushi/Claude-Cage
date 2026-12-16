// The native file chooser answers only the desktop the user is looking at.
// A pending chooser from any other instance (a hidden Claude Desktop, another
// plugin application, a desktop that is not on screen) stays pending until its
// own view is shown.

const desktopKey = (id) => (id ? String(id) : "default");

// nativeChooserDesktops returns the desktop IDs whose upload choosers the
// native bridge may answer now, or null when none may be answered.
export function nativeChooserDesktops({
  settingsOpen = false,
  storageRecovery = false,
  windowVisible = true,
  managementPage = "",
  desktopOpen = false,
  accountPaneIDs = [],
  pluginDesktopOpen = false,
  pluginKey = "",
  pluginInstance = null,
}) {
  if (settingsOpen || storageRecovery || !windowVisible) return null;
  if (pluginDesktopOpen) {
    // Only the running instance the visible application itself reported.
    if (!pluginKey || pluginInstance?.key !== pluginKey || !pluginInstance.id) return null;
    return [pluginInstance.id];
  }
  if (managementPage || !desktopOpen) return null;
  return accountPaneIDs.length ? [...accountPaneIDs] : ["default"];
}

export function nativeChooserMatches(request, desktops) {
  if (!desktops?.length || !request) return false;
  return desktops.includes(desktopKey(request.desktop));
}

// Shared payload for /browser/upload-* and /input/files/* actions so plugin and
// isolated account desktop requests always carry their owning desktop instance ID.
export function fileInputActionPayload(request) {
  const target = request.target || "browser";
  if (target === "browser") return { id: request.id };
  return {
    id: request.id,
    target,
    ...(request.desktop ? { desktop: request.desktop } : {}),
  };
}

// The next poll can still report a chooser if its cancellation didn't reach
// the application. Only repeat the cancellation, never the user's selection.
export async function runNativeDesktopChooser({
  request, state, connection, assertConnection, native, api, onStatus,
}) {
  const body = fileInputActionPayload({ ...request, target: "desktop" });
  assertConnection(connection);
  let failed = false;
  if (state !== "cancel") {
    try {
      const selection = await native("chooseUploadFiles", { multiple: request.multiple });
      assertConnection(connection);
      if (!selection.canceled) {
        await native("uploadHostFiles", { target: "desktop", id: request.id, selection: selection.fileSelection });
        assertConnection(connection);
        await api("/input/files/finish", body);
        onStatus?.("所选文件已交给应用，请在应用中确认上传结果");
        return "done";
      }
    } catch (error) {
      assertConnection(connection);
      failed = true;
      onStatus?.(error.message);
    }
  }
  try {
    await api("/input/files/cancel", body);
    return "done";
  } catch (error) {
    assertConnection(connection);
    if (!failed && !state && error.status !== 409) onStatus?.(error.message);
    return "cancel";
  }
}
