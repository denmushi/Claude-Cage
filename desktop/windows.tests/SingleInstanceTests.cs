using System.IO.Pipes;
using System.Threading.Channels;
using Cage.Windows;

// #1512: an instance whose window is on another Win32 desktop cannot show it
// on this one. A launch on this desktop must ask it to hand over, and still
// only wake an instance that is on the same desktop.
internal static class SingleInstanceTests
{
    public static async Task Run()
    {
        void Check(bool condition, string message) { if (!condition) throw new Exception(message); }

        var desktop = SingleInstance.CurrentDesktop();
        var separator = desktop.IndexOf('\\');
        Check(separator > 0 && separator < desktop.Length - 1, "current desktop was not identified: " + desktop);

        var key = Guid.NewGuid().ToString("N")[..24];
        var here = SingleInstance.DesktopMarker(key, desktop);
        var elsewhere = SingleInstance.DesktopMarker(key, @"WinSta0\exebox-1");
        Check(here == SingleInstance.DesktopMarker(key, desktop.ToLowerInvariant()), "desktop names differing only in case got different markers");
        Check(here != elsewhere, "another desktop shares this desktop's marker");
        Check(here != SingleInstance.DesktopMarker(Guid.NewGuid().ToString("N")[..24], desktop), "another profile shares this profile's marker");

        // What a second launch decides from the marker the running instance holds.
        bool Seen(string marker) { var found = Mutex.TryOpenExisting(marker, out var handle); handle?.Dispose(); return found; }
        Check(!Seen(here), "marker exists before any instance runs");
        using (new Mutex(false, elsewhere))
        {
            Check(SingleInstance.Request(Seen(here)) == SingleInstance.HandOver, "an instance on another desktop was only asked to show its window");
        }
        using (new Mutex(false, here))
        {
            Check(SingleInstance.Request(Seen(here)) == SingleInstance.Wake, "an instance on this desktop was asked to close its window");
        }

        using var lifetime = new CancellationTokenSource(TimeSpan.FromSeconds(30));
        var received = Channel.CreateUnbounded<string>();
        var serving = SingleInstance.Serve(key, () => received.Writer.TryWrite("wake"), () => received.Writer.TryWrite("hand over"), lifetime.Token);

        SingleInstance.Signal(key, SingleInstance.Wake);
        Check(await received.Reader.ReadAsync(lifetime.Token) == "wake", "a wake request did not show the window");
        SingleInstance.Signal(key, SingleInstance.HandOver);
        Check(await received.Reader.ReadAsync(lifetime.Token) == "hand over", "a hand-over request did not reach the running instance");

        // An earlier version's launcher sends the single byte 1.
        using (var legacy = new NamedPipeClientStream(".", "Cage-" + key, PipeDirection.Out, PipeOptions.CurrentUserOnly))
        {
            legacy.Connect(3000); legacy.WriteByte(1);
        }
        Check(await received.Reader.ReadAsync(lifetime.Token) == "wake", "an earlier version's wake request was not served");

        // An unknown request does nothing and leaves the pipe serving.
        using (var unknown = new NamedPipeClientStream(".", "Cage-" + key, PipeDirection.Out, PipeOptions.CurrentUserOnly))
        {
            unknown.Connect(3000); unknown.WriteByte(9);
        }
        SingleInstance.Signal(key, SingleInstance.Wake);
        Check(await received.Reader.ReadAsync(lifetime.Token) == "wake" && !received.Reader.TryRead(out _), "an unknown request was acted on");

        lifetime.Cancel();
        await serving;
    }
}
