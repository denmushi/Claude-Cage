using System.Runtime.ExceptionServices;
using Microsoft.Web.WebView2.WinForms;
using Cage.Windows;

internal static class WebMessageReplyTests
{
    internal static void Run()
    {
        Exception? failure = null;
        var thread = new Thread(() =>
        {
            try { RunOnUiThread(); }
            catch (Exception error) { failure = error; }
        })
        { IsBackground = true, Name = "Cage web message reply regression" };
        thread.SetApartmentState(ApartmentState.STA);
        thread.Start();
        if (!thread.Join(TimeSpan.FromSeconds(15)))
            throw new TimeoutException("Web message reply regression did not complete");
        if (failure != null) ExceptionDispatchInfo.Capture(failure).Throw();
    }

    private static void RunOnUiThread()
    {
        var assertions = 0;
        void Check(bool value, string message)
        {
            assertions++;
            if (!value) throw new InvalidOperationException(message);
        }

        // Reload replaces WebView2 before EnsureCoreWebView2Async finishes.
        // The new control is not disposed, and CoreWebView2 is null. The old
        // reply touched that member and the catch did it again.
        using var host = new Form { ShowInTaskbar = false };
        using var web = new WebView2 { Visible = false };
        host.Controls.Add(web);
        Check(!web.IsDisposed, "fresh WebView2 reported disposed");
        Check(web.CoreWebView2 == null, "uninitialized WebView2 already had a core");
        var crashed = false;
        try { if (!web.IsDisposed) web.CoreWebView2!.PostWebMessageAsJson("{\"id\":\"x\",\"result\":true}"); }
        catch (NullReferenceException) { crashed = true; }
        Check(crashed, "posting through a null CoreWebView2 did not throw; the reload crash can no longer be reproduced");
        WebMessageReply.Post(web, hostDisposed: false, "{\"id\":\"x\",\"result\":true}");
        WebMessageReply.Post(web, hostDisposed: true, "{\"id\":\"x\",\"error\":\"window closed\"}");

        web.Dispose();
        Check(web.IsDisposed, "disposed WebView2 did not report disposed");
        // CoreWebView2 after Dispose is undefined: this SDK does not throw.
        // IsDisposed is checked first so the reply never touches that property.
        WebMessageReply.Post(web, hostDisposed: false, "{\"id\":\"x\",\"error\":\"webview replaced\"}");

        Console.WriteLine($"Windows web message reply: {assertions} assertions passed; null core and disposed control dropped the reply.");
    }
}
