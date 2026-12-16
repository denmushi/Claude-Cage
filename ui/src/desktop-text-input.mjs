export async function commitDesktopText(request, state, text, valid) {
  if (!state.available || !state.context || !valid()) throw new Error("输入位置已失去焦点，请重新点击输入框");
  const session = crypto.randomUUID().replaceAll("-", "");
  const begun = await request({ mode: "begin", context: state.context, session, sequence: 0 });
  if (!begun.available || !valid()) throw new Error("输入位置已失去焦点，请重新点击输入框");
  const result = await request({ mode: "commit", session, sequence: 1, text });
  if (!result.available) throw new Error("文字输入未完成，请重新点击输入框");
}

// Older Desktop sessions expose no editable context and rely on VNC paste.
export function desktopTextInput(client, request, valid, sharedClipboard) {
  let seenContext = false;
  const status = async (session) => {
    const state = await request({ mode: "status", session });
    if (state.available && state.context) seenContext = true;
    return state;
  };
  return {
    status,
    insert(text, { committed = false } = {}) {
      // GTK also commits individual letters. Keep them in the same queue
      // as key events without a clipboard round trip for each character.
      if (!valid(committed)) return Promise.reject(new Error("输入位置已失去焦点，请重新点击输入框"));
      return client.cageRunInput(async (_sendKey, paste) => {
        const state = await status();
        if (!state.available && !seenContext && !sharedClipboard() && valid(committed)) return paste(text);
        return commitDesktopText(request, state, text, () => valid(committed));
      });
    },
  };
}
