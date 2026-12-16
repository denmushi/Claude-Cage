using System.ComponentModel;
using System.Reflection;
using System.Runtime.ExceptionServices;
using System.Runtime.InteropServices;
using System.Text.Json;
using Cage.Windows;

internal static class NativeInputTests
{
    // SetKeyboardState affects only this thread's input-state table. No SendInput,
    // input-queue attachment, visible window, or keyboard LED changes are used.
    internal static void Run()
    {
        Exception? failure = null;
        var thread = new Thread(() => {
            try { RunOnInputThread(); }
            catch (Exception error) { failure = error; }
        }) { IsBackground = true, Name = "Cage native input regression" };
        thread.SetApartmentState(ApartmentState.STA);
        thread.Start();
        if (!thread.Join(TimeSpan.FromSeconds(15))) throw new TimeoutException("Native input regression did not complete");
        if (failure != null) ExceptionDispatchInfo.Capture(failure).Throw();
    }

    private static void RunOnInputThread()
    {
        var assertions = 0;
        void Check(bool value, string message)
        {
            assertions++;
            if (!value) throw new InvalidOperationException(message);
        }

        var events = new List<Dictionary<string, object?>>();
        using var host = new Form { ShowInTaskbar = false };
        using var web = new Panel();
        using var input = new NativeInput(events.Add);
        host.Controls.Add(web);
        host.Controls.Add(input);
        Check(input.ImeMode == ImeMode.NoControl, "native input must leave host IME mode untouched");
        var owner = Guid.NewGuid().ToString();
        Check(input.ProcessRequest(JsonSerializer.SerializeToElement(new {
            owner, operation = "activate", x = 0, y = 0, height = 24,
        }), web, 1, out _), "native input activation rejected");
        Check(!host.Visible, "regression fixture must remain hidden");

        var down = typeof(NativeInput).GetMethod("OnKeyDown", BindingFlags.Instance | BindingFlags.NonPublic)!;
        var press = typeof(NativeInput).GetMethod("OnKeyPress", BindingFlags.Instance | BindingFlags.NonPublic)!;
        var up = typeof(NativeInput).GetMethod("OnKeyUp", BindingFlags.Instance | BindingFlags.NonPublic)!;
        var original = new byte[256];
        if (!GetKeyboardState(original)) throw new Win32Exception(Marshal.GetLastWin32Error());
        try
        {
            foreach (var capsLock in new[] { false, true })
            foreach (var shift in new[] { false, true })
            {
                var state = new byte[256];
                state[(int)Keys.CapsLock] = (byte)(capsLock ? 1 : 0);
                state[(int)Keys.ShiftKey] = state[(int)Keys.LShiftKey] = (byte)(shift ? 0x80 : 0);
                if (!SetKeyboardState(state)) throw new Win32Exception(Marshal.GetLastWin32Error());
                Check(Control.IsKeyLocked(Keys.CapsLock) == capsLock, "thread CapsLock fixture state was not applied");
                Check(((Control.ModifierKeys & Keys.Shift) != 0) == shift, "thread Shift fixture state was not applied");

                void CheckEvent(int index, string kind, string key, string code, bool textKey)
                {
                    var value = events[index];
                    Check(Equals(value["owner"], owner), "input owner changed");
                    Check(Equals(value["kind"], kind), "input event kind changed");
                    Check(Equals(value["key"], key), "input character or command changed");
                    Check(Equals(value["code"], code), "physical key code changed");
                    Check(Equals(value["textKey"], textKey), "text key classification changed");
                    Check(value.TryGetValue("modifierCapsLock", out var locked) && Equals(locked, capsLock),
                        $"CapsLock={capsLock}, Shift={shift}: {kind} {code} lost CapsLock state");
                    Check(Equals(value["shiftKey"], shift), "Shift state changed");
                    Check(Equals(value["ctrlKey"], false) && Equals(value["altKey"], false) && Equals(value["metaKey"], false),
                        "unpressed modifiers leaked into the event");
                }

                // Invoke the actual production WinForms callbacks, including
                // WM_CHAR's character payload rather than rebuilding Key() here.
                events.Clear();
                var modifiers = shift ? Keys.Shift : Keys.None;
                var character = capsLock ^ shift ? 'A' : 'a';
                down.Invoke(input, [new KeyEventArgs(Keys.A | modifiers)]);
                Check(events.Count == 0, "printable keydown must wait for the character callback");
                press.Invoke(input, [new KeyPressEventArgs(character)]);
                up.Invoke(input, [new KeyEventArgs(Keys.A | modifiers)]);
                Check(events.Count == 2, "printable key must produce one down/up pair");
                CheckEvent(0, "keydown", character.ToString(), "KeyA", true);
                CheckEvent(1, "keyup", "a", "KeyA", false);

                // Commands have no KeyPress callback. CapsLock transitions,
                // navigation and Shift must all carry the same state snapshot.
                foreach (var command in new[] {
                    (Keys.CapsLock, "CapsLock", "CapsLock"),
                    (Keys.Left, "ArrowLeft", "ArrowLeft"),
                    (Keys.ShiftKey, "Shift", "ShiftLeft"),
                })
                {
                    events.Clear();
                    down.Invoke(input, [new KeyEventArgs(command.Item1 | modifiers)]);
                    up.Invoke(input, [new KeyEventArgs(command.Item1 | modifiers)]);
                    Check(events.Count == 2, "command must produce one down/up pair");
                    CheckEvent(0, "keydown", command.Item2, command.Item3, false);
                    CheckEvent(1, "keyup", command.Item2, command.Item3, false);
                }
            }

            // Dead-key followed by a non-combining letter emits two WM_CHARs under the same KeyDown:
            // the first goes through Key() and the second must emit committed text so it is not dropped,
            // while normal auto-repeat (with intervening KeyDown) still emits keydown events.
            var neutral = new byte[256];
            if (!SetKeyboardState(neutral)) throw new Win32Exception(Marshal.GetLastWin32Error());
            events.Clear();
            down.Invoke(input, [new KeyEventArgs(Keys.T)]);
            press.Invoke(input, [new KeyPressEventArgs('^')]);
            press.Invoke(input, [new KeyPressEventArgs('t')]);
            up.Invoke(input, [new KeyEventArgs(Keys.T)]);
            Check(events.Count == 3 && Equals(events[0]["kind"], "keydown") && Equals(events[0]["key"], "^") &&
                Equals(events[1]["kind"], "input") && Equals(events[1]["text"], "t") &&
                Equals(events[2]["kind"], "keyup"),
                "second WM_CHAR from a dead-key sequence must emit committed text");

            events.Clear();
            down.Invoke(input, [new KeyEventArgs(Keys.A)]);
            press.Invoke(input, [new KeyPressEventArgs('a')]);
            down.Invoke(input, [new KeyEventArgs(Keys.A)]);
            press.Invoke(input, [new KeyPressEventArgs('a')]);
            up.Invoke(input, [new KeyEventArgs(Keys.A)]);
            Check(events.Count == 3 && Equals(events[0]["kind"], "keydown") && Equals(events[1]["kind"], "keydown") &&
                Equals(events[2]["kind"], "keyup"),
                "auto-repeated keydown+keypress must still emit keydown events");

            // AltGr (Control+Alt) printable ASCII symbol must emit committed text instead of a Ctrl+Alt chord.
            var altGrState = new byte[256];
            altGrState[(int)Keys.ControlKey] = altGrState[(int)Keys.LControlKey] = 0x80;
            altGrState[(int)Keys.Menu] = altGrState[(int)Keys.RMenu] = 0x80;
            if (!SetKeyboardState(altGrState)) throw new Win32Exception(Marshal.GetLastWin32Error());
            events.Clear();
            down.Invoke(input, [new KeyEventArgs(Keys.Q | Keys.Control | Keys.Alt)]);
            press.Invoke(input, [new KeyPressEventArgs('@')]);
            up.Invoke(input, [new KeyEventArgs(Keys.Q | Keys.Control | Keys.Alt)]);
            Check(events.Any(e => Equals(e["kind"], "input") && Equals(e["text"], "@")),
                "AltGr printable ASCII symbol must emit committed text");
        }
        finally
        {
            if (!SetKeyboardState(original)) throw new Win32Exception(Marshal.GetLastWin32Error());
        }
        var restored = new byte[256];
        if (!GetKeyboardState(restored)) throw new Win32Exception(Marshal.GetLastWin32Error());
        Check(original.SequenceEqual(restored), "test thread keyboard state was not restored");

        // The fixture window is never in the foreground, so losing focus here
        // is a switch to another window, as with Alt+Tab.
        var lostFocus = typeof(Control).GetMethod("OnLostFocus", BindingFlags.Instance | BindingFlags.NonPublic)!;
        events.Clear();
        down.Invoke(input, [new KeyEventArgs(Keys.Menu | Keys.Alt)]);
        lostFocus.Invoke(input, [EventArgs.Empty]);
        Check(events.Count == 2 && Equals(events[0]["kind"], "keydown") && Equals(events[1]["kind"], "keyup") &&
            Equals(events[1]["code"], "AltLeft") && Equals(events[1]["owner"], owner),
            "switching windows must release keys still held in the remote field");
        Check(input.ProcessRequest(JsonSerializer.SerializeToElement(new {
            owner, operation = "caret", x = 0, y = 0, height = 24,
        }), web, 1, out _), "switching windows must keep the remote field for reactivation");
        events.Clear();
        lostFocus.Invoke(input, [EventArgs.Empty]);
        Check(events.Count == 0, "released keys must not be released again");

        var readKeyMessage = typeof(NativeInput).GetMethod("ReadKeyMessage", BindingFlags.Instance | BindingFlags.NonPublic)!;
        foreach (var scanCode in new[] { 0x2a, 0x36 }) {
            // WM_KEYDOWN reports VK_SHIFT for both sides; its scan code distinguishes them.
            var message = Message.Create(input.Handle, 0x100, (IntPtr)Keys.ShiftKey, (IntPtr)(1 | (scanCode << 16)));
            readKeyMessage.Invoke(input, [message]);
            down.Invoke(input, [new KeyEventArgs(Keys.ShiftKey | Keys.Shift)]);
        }
        lostFocus.Invoke(input, [EventArgs.Empty]);
        var released = events.Where(e => Equals(e["kind"], "keyup")).Select(e => (string)e["code"]!).Order().ToArray();
        Check(released.SequenceEqual(new[] { "ShiftLeft", "ShiftRight" }),
            "switching windows must release both physical Shift keys");
        Check(!input.ProcessRequest(JsonSerializer.SerializeToElement(new {
            owner = Guid.NewGuid().ToString(), operation = "deactivate",
        }), web, 1, out var returnedFocus), "another owner must not release native input");
        Check(!returnedFocus, "a rejected release must not confirm focus return");
        Check(input.ProcessRequest(JsonSerializer.SerializeToElement(new {
            owner, operation = "deactivate",
        }), web, 1, out returnedFocus), "matching owner release rejected");
        Check(!returnedFocus, "a hidden, unfocused control must not confirm focus return");
        Check(!input.ProcessRequest(JsonSerializer.SerializeToElement(new {
            owner, operation = "caret", x = 0, y = 0, height = 24,
        }), web, 1, out returnedFocus), "a released owner must not update native input");
        Check(!returnedFocus, "a stale owner must not confirm focus return");
        Console.WriteLine($"Windows native input: {assertions} assertions passed; CapsLock on/off, Shift combinations, printable/command down/up, window switch, thread state restored.");
    }

    [DllImport("user32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static extern bool GetKeyboardState([Out] byte[] state);

    [DllImport("user32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static extern bool SetKeyboardState(byte[] state);
}
