using System.Runtime.InteropServices;
using Microsoft.Web.WebView2.WinForms;

namespace Cage.Windows;

internal static class WebMessageReply
{
    // Receive awaits clipboard, file, and session work on an async void handler.
    // Reloading the workbench disposes that WebView2 and assigns a new one before
    // EnsureCoreWebView2Async finishes: IsDisposed is false while CoreWebView2 is
    // null. Both have to be checked. PostWebMessageAsJson can still fail if the
    // browser dies after the check; that failure must not escape, because the
    // catch that reports the original error posts through here too.
    internal static void Post(WebView2 web, bool hostDisposed, string json)
    {
        if (hostDisposed || web.IsDisposed || web.CoreWebView2 == null) return;
        try { web.CoreWebView2.PostWebMessageAsJson(json); }
        catch (InvalidOperationException) { }
        catch (COMException) { }
    }
}
