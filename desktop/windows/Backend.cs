using System.Diagnostics;
using System.Runtime.InteropServices;
using System.Text;
using System.Text.Json;
using Microsoft.Win32.SafeHandles;

namespace Cage.Windows;

internal static class Backend
{
    // Allow the Go stop-job deadline plus backend handoff and startup.
    internal static readonly TimeSpan UpdateStopDeadline = TimeSpan.FromMinutes(9);

    public static bool ClientOnly => File.Exists(Path.Combine(AppContext.BaseDirectory, "resources", "client-only"));
    private static string ConfigPath => Path.GetFullPath(
        Environment.GetEnvironmentVariable("CLAUDE_CAGE_CONFIG") is { Length: > 0 } configured
            ? configured : Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), ".claude-cage", ClientOnly ? "client" : "", "config.json"));
    public static string Root => Path.GetDirectoryName(ConfigPath)!;
    public static string Executable => Path.Combine(AppContext.BaseDirectory, "resources", "cage.exe");

    public static List<Process> CaptureSmokeControllers()
    {
        var processes = new List<Process>();
        try
        {
            foreach (var profile in new[] { Root, Path.Combine(Root, "desktop-entry") })
            {
                var record = Path.Combine(profile, "control.json");
                if (!File.Exists(record)) continue;
                using var data = JsonDocument.Parse(File.ReadAllText(record));
                Process process;
                try { process = Process.GetProcessById(data.RootElement.GetProperty("pid").GetInt32()); }
                catch (ArgumentException) { continue; } // It already exited.
                try
                {
                    // Pin the actual process handle before requesting shutdown.
                    // A released profile lock alone does not release its image.
                    _ = process.SafeHandle;
                    if (process.HasExited) { process.Dispose(); continue; }
                    if (!SameFile(ProcessImage(process), Executable))
                        throw new IOException("自检后台身份与当前应用不符，未等待其他程序");
                    processes.Add(process);
                }
                catch { process.Dispose(); throw; }
            }
            return processes;
        }
        catch { foreach (var process in processes) process.Dispose(); throw; }
    }

    [DllImport("kernel32.dll", EntryPoint = "QueryFullProcessImageNameW", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern bool QueryFullProcessImageName(SafeProcessHandle process, int flags, StringBuilder name, ref int size);

    // Read the image path through the handle pinned above. MainModule enumerates
    // modules and is null for a process that has just started.
    internal static string ProcessImage(Process process)
    {
        var handle = process.SafeHandle;
        if (!OperatingSystem.IsWindows()) return process.MainModule?.FileName ?? throw new IOException("无法读取进程的程序路径");
        var size = 32768;
        var name = new StringBuilder(size);
        if (!QueryFullProcessImageName(handle, 0, name, ref size))
            throw new IOException($"无法读取进程的程序路径（Win32 错误 {Marshal.GetLastWin32Error()}）");
        return name.ToString(0, size);
    }

    [StructLayout(LayoutKind.Sequential)] private struct FileIdInfo { public ulong Volume, IdLow, IdHigh; }
    [StructLayout(LayoutKind.Sequential)] private struct FileInformation
    {
        public uint Attributes, CreationLow, CreationHigh, AccessLow, AccessHigh, WriteLow, WriteHigh;
        public uint VolumeSerial, SizeHigh, SizeLow, Links, IndexHigh, IndexLow;
    }

    [DllImport("kernel32.dll", EntryPoint = "CreateFileW", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern SafeFileHandle CreateFile(string path, uint access, uint share, IntPtr security, uint disposition, uint flags, IntPtr template);
    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool GetFileInformationByHandleEx(SafeFileHandle file, int kind, out FileIdInfo info, uint size);
    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool GetFileInformationByHandle(SafeFileHandle file, out FileInformation info);

    // Compare files, not spellings. The kernel reports a process image with
    // junctions, symbolic links and substituted drives resolved, while
    // AppContext.BaseDirectory keeps the path the package was started through.
    // Any failure to establish both identities throws, so a caller never
    // accepts a process it could not verify.
    internal static bool SameFile(string first, string second)
    {
        if (!OperatingSystem.IsWindows())
            return string.Equals(Path.GetFullPath(first), Path.GetFullPath(second), StringComparison.OrdinalIgnoreCase);
        // Keep both file objects open while comparing their identities.
        using var a = OpenIdentity(first);
        using var b = OpenIdentity(second);
        return FileIdentity(a) == FileIdentity(b);
    }

    private static SafeFileHandle OpenIdentity(string path)
    {
        // FILE_READ_ATTRIBUTES with full sharing opens a running image. Reparse
        // points are followed, and a directory cannot be opened as a file.
        var file = CreateFile(Path.GetFullPath(path), 0x80, 7, IntPtr.Zero, 3, 0, IntPtr.Zero);
        if (file.IsInvalid)
        {
            var error = Marshal.GetLastWin32Error();
            file.Dispose();
            throw new IOException($"无法确认程序文件身份（Win32 错误 {error}）");
        }
        return file;
    }

    private static (bool Extended, ulong Volume, ulong High, ulong Low) FileIdentity(SafeFileHandle file)
    {
        // FileIdInfo carries the 128-bit ID that ReFS requires.
        if (GetFileInformationByHandleEx(file, 18, out var id, (uint)Marshal.SizeOf<FileIdInfo>()))
        {
            if ((id.IdHigh | id.IdLow) == 0) throw new IOException("无法取得有效的程序文件标识");
            return (true, id.Volume, id.IdHigh, id.IdLow);
        }
        // Older filesystems can expose only the legacy volume and file index.
        var error = Marshal.GetLastWin32Error();
        if (error is not (1 or 50 or 87)) throw new IOException($"无法确认程序文件身份（Win32 错误 {error}）");
        if (!GetFileInformationByHandle(file, out var info))
            throw new IOException($"无法确认程序文件身份（Win32 错误 {Marshal.GetLastWin32Error()}）");
        if ((info.IndexHigh | info.IndexLow) == 0) throw new IOException("无法取得有效的程序文件标识");
        return (false, info.VolumeSerial, 0, ((ulong)info.IndexHigh << 32) | info.IndexLow);
    }

    public static ProcessStartInfo StartInfo(string executable, params string[] arguments)
    {
        var start = new ProcessStartInfo(executable) {
            UseShellExecute = false, CreateNoWindow = true, RedirectStandardOutput = true,
            RedirectStandardError = true, StandardOutputEncoding = Encoding.UTF8, StandardErrorEncoding = Encoding.UTF8,
            WorkingDirectory = AppContext.BaseDirectory,
        };
        // Helpers execute outside the installed directory. Keep an explicitly
        // selected relative profile bound to the same absolute file.
        start.Environment["CLAUDE_CAGE_CONFIG"] = ConfigPath;
        if (arguments.Length > 0 && arguments[0] == "desktop") start.Environment["CAGE_DESKTOP_OWNER_PID"] = Environment.ProcessId.ToString();
        foreach (var arg in arguments) start.ArgumentList.Add(arg);
        return start;
    }

    public static Task<(int Exit, JsonElement Data)> Json(string[] arguments, CancellationToken cancellation = default, TimeSpan? deadline = null, int outputLimit = 65536) =>
        JsonAt(Executable, arguments, cancellation, deadline, outputLimit);

    internal sealed class DesktopFailure(string code) : IOException(code);

    public static async Task<(int Exit, JsonElement Data)> JsonAt(string executable, string[] arguments, CancellationToken cancellation = default, TimeSpan? deadline = null, int outputLimit = 65536)
    {
        using var timeout = CancellationTokenSource.CreateLinkedTokenSource(cancellation);
        timeout.CancelAfter(deadline ?? TimeSpan.FromMinutes(3));
        using var process = new Process { StartInfo = StartInfo(executable, arguments) };
        bool desktop = arguments is ["desktop", ..];
        try
        {
            if (!process.Start()) throw new IOException("无法启动 Cage 后台");
        }
        catch (System.ComponentModel.Win32Exception error) when (desktop)
        {
            throw new DesktopFailure($"launch={error.NativeErrorCode}");
        }
        using var abort = timeout.Token.Register(() => { try { if (!process.HasExited) process.Kill(); } catch (InvalidOperationException) { } });
        try
        {
            var errors = Drain(process.StandardError, timeout.Token);
            var text = await ReadLimited(process.StandardOutput, outputLimit, timeout.Token);
            await process.WaitForExitAsync(timeout.Token); await errors;
            var exit = process.ExitCode;
            try
            {
                using var document = JsonDocument.Parse(text);
                var data = document.RootElement;
                if (!desktop) return (exit, data.Clone());
                var status = data.ValueKind == JsonValueKind.Object ? data.Text("status") : "";
                if (status == "error" ? data.Text("message").Length > 0 : exit == 0 && status.Length > 0)
                    return (exit, data.Clone());
            }
            catch (JsonException)
            {
                if (!desktop) throw new IOException("Cage 后台未返回有效状态，请查看工作台日志");
            }
            throw new DesktopFailure(exit != 0 ? $"exit={exit}" : text.Length == 0 ? "stdout=empty" : "stdout=invalid-json");
        }
        finally
        {
            if (!process.HasExited) { process.Kill(); await process.WaitForExitAsync(); }
        }
    }

    public static async Task<string> ReadLimited(StreamReader reader, int limit, CancellationToken token)
    {
        var text = new StringBuilder(); var buffer = new char[4096]; int count;
        while ((count = await reader.ReadAsync(buffer.AsMemory(), token)) > 0)
        {
            text.Append(buffer, 0, count);
            if (text.Length > limit) throw new IOException("后台响应超过允许大小");
        }
        return text.ToString();
    }

    public static async Task Drain(StreamReader reader, CancellationToken token)
    {
        var buffer = new char[4096];
        while (await reader.ReadAsync(buffer.AsMemory(), token) > 0) { }
    }
    public static async Task Report(string message)
    {
        try
        {
            using var process = new Process { StartInfo = StartInfo(Executable, "diagnostic-event") };
            process.StartInfo.RedirectStandardInput = true;
            if (!process.Start()) return;
            await process.StandardInput.WriteAsync(JsonSerializer.Serialize(new { source = "native", message = message[..Math.Min(message.Length, 4096)] }));
            process.StandardInput.Close();
            using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(5));
            await process.WaitForExitAsync(timeout.Token);
        }
        catch (Exception) { /* Logging failure must not recurse or replace the original error. */ }
    }
    public static string Text(this JsonElement data, string name) =>
        data.TryGetProperty(name, out var value) && value.ValueKind == JsonValueKind.String ? value.GetString()! : "";
}
