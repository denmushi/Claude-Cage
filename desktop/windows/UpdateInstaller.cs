using System.Diagnostics;
using System.Security.Cryptography;
using System.Text.Json;

namespace Cage.Windows;

internal static class UpdateInstaller
{
    [System.Runtime.InteropServices.DllImport("user32.dll", CharSet = System.Runtime.InteropServices.CharSet.Unicode)]
    private static extern int MessageBoxW(IntPtr owner, string text, string title, uint flags);
    private const string InstallationMutex = @"Global\Cage.Installation";
    // NSIS may spell a folder with "..", "." or a trailing separator; each
    // spelling of one folder must name the same lock.
    private static string FolderKey(string target) =>
        Convert.ToHexString(SHA256.HashData(System.Text.Encoding.UTF8.GetBytes(
            Path.TrimEndingDirectorySeparator(Path.GetFullPath(target)).ToUpperInvariant())));
    private static string TransactionMutex(string target) => @"Global\Cage.Update-" + FolderKey(target);
    // NSIS derives the same name through installation-files.ps1 -Operation lock-key.
    internal static string FolderInstallationMutex(string target) => InstallationMutex + "-" + FolderKey(target);

    // NSIS only probes the installed images once before unpacking. A Cage
    // started after that keeps running from the folder detach renames.
    // Only locks for this folder count: the shared installation mutex is also
    // held while another account installs into its own folder.
    public static bool InstallationInProgress(string target, bool launchedByUpdate)
    {
        return Exists(FolderInstallationMutex(target)) || (!launchedByUpdate && Exists(TransactionMutex(target)));
        static bool Exists(string name)
        {
            try
            {
                if (!Mutex.TryOpenExisting(name, out var mutex)) return false;
                mutex.Dispose(); return true;
            }
            catch (UnauthorizedAccessException) { return true; }
            catch (IOException) { return false; }
        }
    }

    private static string PowerShell => Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.System), "WindowsPowerShell", "v1.0", "powershell.exe");

    // installation-files.ps1, which NSIS and recovery both run, needs .NET calls
    // and Add-Type. A WDAC or AppLocker policy that locks PowerShell to
    // ConstrainedLanguage stops it before it runs. Check before the environment stops.
    internal static async Task RequireFullLanguagePowerShell(CancellationToken cancellation)
    {
        using var process = new Process { StartInfo = Backend.StartInfo(PowerShell, "-NoProfile", "-NonInteractive", "-Command", "$ExecutionContext.SessionState.LanguageMode") };
        if (!process.Start()) throw new IOException("无法启动 Windows PowerShell");
        using var abort = cancellation.Register(() => { try { if (!process.HasExited) process.Kill(); } catch (InvalidOperationException) { } });
        var errors = Backend.Drain(process.StandardError, cancellation);
        var mode = await Backend.ReadLimited(process.StandardOutput, 4096, cancellation);
        await process.WaitForExitAsync(cancellation);
        await errors;
        if (process.ExitCode == 0 && mode.Trim() != "FullLanguage")
            throw new IOException("系统的 WDAC 或 AppLocker 策略把 Windows PowerShell 限制为受限语言模式（ConstrainedLanguage），无法安装更新，原应用已保留。请联系设备管理员调整策略后重试。");
    }

    internal static async Task RecoverPendingTransaction(string target, CancellationToken cancellation)
    {
        var receipt = target + ".cage-installation.json";
        if (!File.Exists(receipt)) return;
        using var update = new Mutex(false, TransactionMutex(target), out var ownsUpdate);
        if (!ownsUpdate) throw new IOException("另一个更新正在进行，请稍后重试");
        using var install = new Mutex(false, InstallationMutex, out var ownsInstall);
        if (!ownsInstall) throw new IOException("另一个安装或卸载正在进行，请稍后重试");
        if (File.Exists(receipt))
            await PreserveFiles("recover-rollback", "", target, receipt, cancellation: cancellation);
        UpdateRecovery.EnsureNoPendingTransaction(target);
    }

    public static void VerifyArchive(string path, string hash, string version, string publisher)
    {
        UpdatePolicy.DownloadPath(path, AppUpdater.Root); UpdatePolicy.PlainPath(path);
        if (new FileInfo(path).Length is <= 0 or > (2L << 30)) throw new IOException("安装包大小无效");
        using var stream = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.Read);
        var actual = Convert.ToHexString(SHA256.HashData(stream));
        if (hash.Length != 64 || !string.Equals(actual, hash, StringComparison.OrdinalIgnoreCase))
            throw new IOException("安装包下载后发生变化，请重新下载");
        Authenticode.SamePublisher(path, publisher);
        var metadata = FileVersionInfo.GetVersionInfo(path);
        if (metadata.ProductName != "Cage" || metadata.ProductVersion != version)
            throw new IOException("安装包产品身份或版本不匹配");
    }

    // Only fixed status codes cross the pipe. File system errors can contain private paths.
    internal const string InvalidInstallation = "INVALID_INSTALLATION";
    internal const string InvalidPackage = "INVALID_PACKAGE";
    internal const string ClientChanged = "CLIENT_CHANGED";
    internal const string BackupFailed = "BACKUP_FAILED";

    public static async Task<int> Run(string? installerDiagnostics = null)
    {
        InstallPlan? plan = null;
        string? preparationFailure = InvalidInstallation;
        string? backup = null;
        var installerStarted = false;
        var committed = false;
        var succeeded = false;
        var registrationIncomplete = false;
        Process? launched = null;
        Mutex? transaction = null;
        try
        {
            using var inputTimeout = new CancellationTokenSource(TimeSpan.FromMinutes(5));
            var line = await Console.In.ReadLineAsync(inputTimeout.Token);
            if (line == null || line.Length > 16384) return 1;
            plan = JsonSerializer.Deserialize<InstallPlan>(line) ?? throw new IOException("安装计划无效");
            if (!Guid.TryParse(plan.Confirmation, out _) || !Path.IsPathFullyQualified(plan.Target) || plan.Target.Contains('"') ||
                plan.Target.TrimEnd(Path.DirectorySeparatorChar) != plan.Target ||
                string.Equals(Path.GetPathRoot(plan.Target), plan.Target, StringComparison.OrdinalIgnoreCase))
                throw new IOException("安装目标无效");
            UpdatePolicy.PlainPath(plan.Target); UpdatePolicy.PlainPath(AppUpdater.Root);
            // Also release an inherited install-directory lock when this helper
            // is invoked by a launcher that did not choose a safe directory.
            Directory.SetCurrentDirectory(AppUpdater.Root);
            if (File.ReadAllText(Path.Combine(plan.Target, "Cage.install-id")).Trim() != "io.github.lee-xeo.claude-cage")
                throw new IOException("请先使用 Cage 安装程序安装应用，再自动更新");
            UpdateRecovery.EnsureNoPendingTransaction(plan.Target);
            var original = Path.Combine(plan.Target, "Cage.exe");
            string targetPublisher;
            if (plan.UnsignedSource)
            {
                if (!string.Equals(plan.Publisher, Authenticode.OfficialPublisherKey, StringComparison.Ordinal))
                    throw new IOException("安装计划发布者不匹配");
                targetPublisher = Authenticode.OfficialPublisherKey;
            }
            else
            {
                var ownPublisher = Authenticode.OwnPublisher();
                if (plan.Publisher != ownPublisher) throw new IOException("安装计划发布者不匹配");
                Authenticode.SamePublisher(original, ownPublisher);
                targetPublisher = ownPublisher;
            }
            if (!UpdatePolicy.IsNewer(plan.Version, FileVersionInfo.GetVersionInfo(original).ProductVersion ?? ""))
                throw new IOException("更新版本必须高于当前安装版本");
            preparationFailure = InvalidPackage;
            VerifyArchive(plan.Archive, plan.Digest, plan.Version, targetPublisher);
            // Hold the verified file open without write/delete sharing until the
            // installer exits. Another process cannot swap it after verification.
            await using var archiveLock = new FileStream(plan.Archive, FileMode.Open, FileAccess.Read, FileShare.Read);
            VerifyArchive(plan.Archive, plan.Digest, plan.Version, targetPublisher);
            preparationFailure = ClientChanged;
            using var parent = new UpdateProcess(plan.ParentPid, plan.ParentStartTicks).Pin(original);
            using var relay = plan.Clients?.Relay?.Pin(original);
            using var terminal = plan.Clients?.Terminal?.Pin(UpdateRecovery.BackendPath(plan.Target));
            // Different profiles can refer to one installed program. Keep its
            // snapshot, replacement and potential recovery in a single transaction.
            preparationFailure = BackupFailed;
            transaction = new Mutex(false, TransactionMutex(plan.Target), out bool onlyInstaller);
            if (!onlyInstaller) { Console.WriteLine("BUSY"); await Console.Out.FlushAsync(); return 1; }
            backup = Path.Combine(AppUpdater.Root, "previous-" + plan.Confirmation);
            if (Directory.Exists(backup)) throw new IOException("更新备份目录已存在");
            // Preparation is reversible and completes before the controller stops.
            CopyTree(plan.Target, backup);
            if (plan.UnsignedSource)
            {
                var backupBackend = UpdateRecovery.BackendPath(backup);
                UpdatePolicy.PlainPath(backupBackend);
                if (!File.Exists(backupBackend)) throw new IOException("原应用备份缺少必要组件");
            }
            else
            {
                Authenticode.SamePublisher(UpdateRecovery.BackendPath(backup), targetPublisher);
            }
            preparationFailure = null;
            Console.WriteLine("READY"); await Console.Out.FlushAsync();
            if (await Console.In.ReadLineAsync(inputTimeout.Token) != "COMMIT") return 1;
            committed = true;
            if (plan.Clients != null)
            {
                // The caller may release its executable as soon as it receives this acknowledgement.
                try { Console.WriteLine("COMMITTED"); await Console.Out.FlushAsync(); }
                catch (IOException) { } // An accepted installation survives its caller disconnecting.
            }
            await Task.WhenAll(new[] { parent, relay, terminal }.OfType<Process>().Select(process => process.WaitForExitAsync()))
                .WaitAsync(TimeSpan.FromSeconds(45));
            VerifyArchive(plan.Archive, plan.Digest, plan.Version, targetPublisher);
            // NSIS requires /D= to be the final, unquoted argument; the executable
            // path is passed separately and no command shell is involved.
            var diagnosticOption = installerDiagnostics == null ? "" : $"/DIAGNOSTICS=\"{installerDiagnostics}\" ";
            // A record older than this launch belongs to an earlier setup run.
            var installerLaunched = DateTime.UtcNow;
            using (var installer = Process.Start(new ProcessStartInfo(plan.Archive) {
                UseShellExecute = false, CreateNoWindow = true,
                Arguments = "/S /UPDATE " + InstallerExit.RegistrationSwitch + " " + diagnosticOption + "/D=" + plan.Target,
                WorkingDirectory = Path.GetDirectoryName(plan.Archive),
            }) ?? throw new IOException("无法启动 Windows 安装器"))
            {
                installerStarted = true;
                try { await installer.WaitForExitAsync().WaitAsync(TimeSpan.FromMinutes(10)); }
                catch (TimeoutException) { if (!installer.HasExited) installer.Kill(true); await installer.WaitForExitAsync(); throw; }
                // installer-exit-codes.nsh: files are published, registration is not.
                // Any other non-zero code, including 2, still rolls the update back.
                registrationIncomplete = InstallerExit.PublishedWithIncompleteRegistration(installer.ExitCode);
                if (installer.ExitCode != 0 && !registrationIncomplete)
                    throw new IOException($"Windows 安装程序未完成安装（退出码 {installer.ExitCode}）" +
                        InstallerFailureDetail(installerDiagnostics ?? Path.Combine(Path.GetTempPath(), "Cage-setup-diagnostics.json"), installerLaunched));
            }
            EnsureInstallationComplete(plan.Target);
            Authenticode.SamePublisher(original, targetPublisher);
            if (FileVersionInfo.GetVersionInfo(original).ProductVersion != plan.Version)
                throw new IOException("安装后版本不匹配");
            var marker = Path.Combine(AppUpdater.Root, "launch-" + plan.Confirmation + ".json");
            if (File.Exists(marker)) File.Delete(marker);
            var launch = new ProcessStartInfo(original) { UseShellExecute = false, WorkingDirectory = plan.Target };
            launch.Environment["CAGE_UPDATE_CONFIRMATION"] = plan.Confirmation;
            launched = Process.Start(launch) ?? throw new IOException("新版 Cage 无法启动");
            var deadline = DateTime.UtcNow.AddSeconds(120);
            var ready = false;
            while (DateTime.UtcNow < deadline && !launched.HasExited)
            {
                if (File.Exists(marker) && new FileInfo(marker).Length < 16384)
                {
                    try
                    {
                        var confirmation = JsonDocument.Parse(await File.ReadAllTextAsync(marker)).RootElement;
                        ready = confirmation.Text("version") == plan.Version;
                    }
                    catch (IOException) { }
                    catch (JsonException) { }
                    if (ready) break;
                }
                await Task.Delay(500);
            }
            if (!ready) throw new IOException("新版工作台未能完成启动确认");
            succeeded = true;
            var message = "Cage 已更新至 " + plan.Version;
            if (registrationIncomplete)
                message += "。卸载注册或用户 PATH 注册未完成，程序文件已保留。请从安装目录启动，或在普通用户会话中重新注册。";
            Result(true, message);
            // The currently executing helper cannot delete itself on Windows.
            // Keep this small signed file; the next successful update may remove it.
            return 0;
        }
        catch (Exception error)
        {
            if (succeeded) return 0;
            // New callers report preparation failures immediately. Keep the startup
            // receipt for legacy callers and for outcomes after COMMIT only.
            if (!committed && plan?.ReportPreparationFailure == true)
            {
                if (preparationFailure != null)
                {
                    try { Console.WriteLine(preparationFailure); await Console.Out.FlushAsync(); }
                    catch (IOException) { } // Caller already closed its end of the pipe.
                }
                return 1;
            }
            var detail = error.Message;
            var recoveryIncomplete = false;
            if (committed && plan != null && backup != null)
            {
                try
                {
                    // NSIS and this helper both require a newly created named
                    // object and retain its handle for the entire transaction.
                    using var installationLock = new Mutex(false, InstallationMutex, out var ownsInstallation);
                    if (!ownsInstallation) throw new IOException("另一个安装或卸载正在进行，已保留更新备份，请等待完成后恢复。");
                    EnsureInstallationComplete(plan.Target);
                    if (UpdateRecovery.OriginalIntact(plan.Target, backup))
                    {
                        if (!plan.UnsignedSource) Authenticode.SamePublisher(Path.Combine(plan.Target, "Cage.exe"), plan.Publisher);
                        Result(false, "更新未完成，原应用已保留：" + detail);
                        UpdateRecovery.CleanupDirectory(backup); backup = null;
                        // The restored App refuses to start while the transaction lock exists.
                        installationLock.Dispose(); transaction?.Dispose(); transaction = null;
                        Process.Start(new ProcessStartInfo(Path.Combine(plan.Target, "Cage.exe")) { UseShellExecute = false, WorkingDirectory = plan.Target });
                        return 1;
                    }
                    if (!installerStarted) throw new IOException("原应用在安装前发生变化，备份已保留，请核对安装目录后重试。");
                    // Stop the exact new controller through its lifecycle API before
                    // restoring files. Never kill other Cage instances by name.
                    if (!plan.UnsignedSource) Authenticode.SamePublisher(UpdateRecovery.BackendPath(backup), plan.Publisher);
                    await UpdateRecovery.PrepareRollback(backup);
                    var appStopped = false;
                    if (launched is { HasExited: false }) { launched.Kill(); await launched.WaitForExitAsync(); appStopped = true; }
                    // A stopped App cannot restart the controller; stop the one it
                    // may have started since the first lifecycle request.
                    if (await UpdateRecovery.StopInstalledApps(plan.Target) || appStopped) await UpdateRecovery.PrepareRollback(backup);
                    await UpdateRecovery.WaitForInstalledProcesses(plan.Target, TimeSpan.FromSeconds(30));
                    var restored = plan.Target + ".restore-" + plan.Confirmation;
                    var failed = plan.Target + ".failed-" + plan.Confirmation;
                    CopyTree(backup, restored);
                    var receipt = plan.Target + ".cage-installation.json";
                    await PreserveFiles("prepare", plan.Target, restored, receipt, failed);
                    // The installation folder and its CageData stay in place,
                    // as in NSIS: only the other top-level entries move.
                    await PreserveFiles("detach", plan.Target, failed, receipt);
                    try
                    {
                        await PreserveFiles("move", failed, restored, receipt);
                        await PreserveFiles("attach", restored, plan.Target, receipt);
                    }
                    catch
                    {
                        await PreserveFiles("restore", restored, failed, receipt);
                        await PreserveFiles("attach", failed, plan.Target, receipt);
                        await PreserveFiles("complete", "", plan.Target, receipt);
                        throw;
                    }
                    await UpdateRecovery.StopDetachedCandidate(backup, failed, TimeSpan.FromSeconds(30));
                    await PreserveFiles("cleanup", failed, plan.Target, receipt);
                    EnsureInstallationComplete(plan.Target);
                    UpdateRecovery.CleanupDirectory(backup); backup = null;
                    Result(false, "更新未完成，已恢复原应用：" + detail);
                    installationLock.Dispose(); transaction?.Dispose(); transaction = null;
                    Process.Start(new ProcessStartInfo(Path.Combine(plan.Target, "Cage.exe")) { UseShellExecute = false, WorkingDirectory = plan.Target });
                    return 1;
                }
                catch (Exception recovery)
                {
                    recoveryIncomplete = true;
                    detail += "。自动恢复未完成。" + recovery.Message;
                    if (File.Exists(plan.Target + ".cage-installation.json"))
                        detail += "。恢复目录记录在 " + plan.Target + ".cage-installation.json";
                    if (backup != null) detail += "。程序备份保留在 " + backup;
                }
            }
            Result(false, "更新未完成：" + detail);
            if (recoveryIncomplete && OperatingSystem.IsWindows())
            {
                // The launch guard reads a held transaction as an update in progress,
                // so opening Cage would do nothing until this dialog is dismissed.
                transaction?.Dispose(); transaction = null;
                MessageBoxW(IntPtr.Zero, detail, "Cage 更新需要恢复", 0x00010010);
            }
            return 1;
        }
        finally
        {
            launched?.Dispose();
            if (succeeded && plan != null && backup != null)
                UpdateRecovery.CleanupAfterSuccess(backup, Path.GetDirectoryName(plan.Archive)!, Path.Combine(AppUpdater.Root, "launch-" + plan.Confirmation + ".json"));
            else if (!committed) UpdateRecovery.CleanupDirectory(backup);
            transaction?.Dispose();
        }
    }

    // The images Cage.nsi's ProbeApplicationStopped/CheckStopped probe before
    // replacing an installation, relative to the installation folder.
    internal static readonly string[] ProbedApplicationFiles =
        ["Cage.exe", @"resources\cage.exe", @"resources\mihomo.exe", @"resources\runtime\qemu\qemu-system-x86_64.exe"];

    // NSIS stops with application_file_in_use when an exclusive open of one of
    // those images fails, at checking_destination or rechecking_running_application.
    // Its record then names the image in busyFile. Only a known relative image
    // is echoed back; the probe cannot tell which process holds it, so none is named.
    internal static string InstallerFailureDetail(string path, DateTime notBeforeUtc)
    {
        try
        {
            var record = new FileInfo(path);
            if (!record.Exists || record.Length is 0 or > 16384 || (record.Attributes & FileAttributes.ReparsePoint) != 0) return "";
            // FAT and some network volumes keep two-second write times.
            if (record.LastWriteTimeUtc < notBeforeUtc.AddSeconds(-2)) return "";
            using var document = JsonDocument.Parse(File.ReadAllText(path));
            var root = document.RootElement;
            if (root.ValueKind != JsonValueKind.Object) return "";
            var helperExit = root.Text("helperExit");
            if (helperExit != "application_file_in_use" && !helperExit.StartsWith("application_file_in_use/", StringComparison.Ordinal)) return "";
            var busy = root.Text("busyFile");
            var known = Array.Find(ProbedApplicationFiles, file => string.Equals(file, busy, StringComparison.Ordinal));
            return known == null
                ? "。安装目录中的程序文件仍被占用。请退出 Cage 并停止环境；环境已停止时，请关闭正在使用安装目录文件的其他程序后重试"
                : "。安装目录中的 " + known + " 仍被占用。请退出 Cage 并停止环境；环境已停止时，请关闭正在使用此文件的其他程序后重试";
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException or JsonException) { return ""; }
    }

    private static void Result(bool success, string message)
    {
        try
        {
            Directory.CreateDirectory(AppUpdater.Root); UpdatePolicy.PlainPath(AppUpdater.Root);
            File.WriteAllText(Path.Combine(AppUpdater.Root, "last-result.json"), JsonSerializer.Serialize(new { success, message }));
        }
        catch (IOException) { }
        catch (UnauthorizedAccessException) { }
    }

    private static void EnsureInstallationComplete(string target)
    {
        var receipt = target + ".cage-installation.json";
        if (!File.Exists(receipt) && Directory.Exists(target)) return;
        var message = "安装目录或个人文件仍需恢复，已停止自动启动。请保留并检查 " + receipt;
        if (File.Exists(receipt) && new FileInfo(receipt).Length <= 16 * 1024 * 1024)
        {
            try
            {
                using var document = JsonDocument.Parse(File.ReadAllText(receipt));
                foreach (var name in new[] { "stagePath", "backupPath" })
                    if (document.RootElement.Text(name) is { Length: > 0 } path) message += "。保留目录 " + path;
            }
            catch (Exception error) when (error is IOException or JsonException or InvalidOperationException) { }
        }
        throw new IOException(message);
    }

    private static async Task PreserveFiles(string operation, string source, string target, string receipt, string? backupPath = null, CancellationToken cancellation = default)
    {
        var directory = receipt + ".helper-" + Guid.NewGuid().ToString("N");
        Directory.CreateDirectory(directory);
        var script = Path.Combine(directory, "installation-files.ps1");
        try
        {
            await using (var resource = typeof(UpdateInstaller).Assembly.GetManifestResourceStream("Cage.InstallationFiles.ps1")
                ?? throw new IOException("缺少安装文件保留组件"))
            await using (var output = File.Create(script)) { await resource.CopyToAsync(output); }
            await using (var resource = typeof(UpdateInstaller).Assembly.GetManifestResourceStream("Cage.VerifiedFileDeletion.cs")
                ?? throw new IOException("缺少安装文件校验组件"))
            await using (var output = File.Create(Path.Combine(directory, "verified-file-deletion.cs"))) { await resource.CopyToAsync(output); }
            using var deadline = CancellationTokenSource.CreateLinkedTokenSource(cancellation);
            deadline.CancelAfter(TimeSpan.FromMinutes(10));
            var arguments = new List<string> { "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script,
                "-Operation", operation, "-Source", source, "-Target", target, "-Receipt", receipt, "-LegacyTarget", "-KeepInPlace", "CageData" };
            if (backupPath != null) { arguments.Add("-Backup"); arguments.Add(backupPath); }
            using var process = new Process { StartInfo = Backend.StartInfo(PowerShell, arguments.ToArray()) };
            if (!process.Start()) throw new IOException("无法启动安装文件保留组件");
            using var abort = deadline.Token.Register(() => { try { if (!process.HasExited) process.Kill(); } catch (InvalidOperationException) { } });
            var outputText = Backend.ReadLimited(process.StandardOutput, 65536, deadline.Token);
            var errorText = Backend.ReadLimited(process.StandardError, 65536, deadline.Token);
            // Cancellation kills the helper. Keep the transaction locks until it exits.
            await process.WaitForExitAsync();
            await outputText;
            var error = await errorText;
            deadline.Token.ThrowIfCancellationRequested();
            if (process.ExitCode != 0) throw new IOException("安装文件保留未完成：" + error.Trim());
        }
        finally
        {
            UpdateRecovery.CleanupDirectory(directory);
        }
    }

    private static void CopyTree(string source, string target)
    {
        source = Path.GetFullPath(source).TrimEnd(Path.DirectorySeparatorChar);
        target = Path.GetFullPath(target).TrimEnd(Path.DirectorySeparatorChar);
        var comparison = OperatingSystem.IsWindows() ? StringComparison.OrdinalIgnoreCase : StringComparison.Ordinal;
        if (string.Equals(source, target, comparison) || target.StartsWith(source + Path.DirectorySeparatorChar, comparison))
            throw new InvalidDataException("更新备份目录位于程序目录内，无法安全备份。请使用完整安装包手动更新。");
        UpdatePolicy.PlainPath(source); UpdatePolicy.PlainPath(target); Directory.CreateDirectory(target);
        HashSet<string>? owned = null;
        var manifest = Path.Combine(source, "Cage.install-files.json");
        if (File.Exists(manifest) && (File.GetAttributes(manifest) & FileAttributes.ReparsePoint) == 0)
        {
            try
            {
                using var document = JsonDocument.Parse(File.ReadAllText(manifest));
                if (document.RootElement.GetProperty("version").GetInt32() == 1)
                {
                    var paths = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
                    foreach (var entry in document.RootElement.GetProperty("files").EnumerateArray())
                    {
                        var path = entry.GetProperty("path").GetString();
                        var digest = entry.GetProperty("sha256").GetString();
                        if (string.IsNullOrEmpty(path) || path.StartsWith('/') || path.Contains('\\') || path.Contains(':') ||
                            path.Split('/').Any(part => part is "." or "..") || digest?.Length != 64 || !digest.All(char.IsAsciiHexDigit))
                            throw new JsonException("Invalid installation file record");
                        paths.Add(path);
                    }
                    if (paths.Count > 0) { paths.Add("Cage.install-files.json"); owned = paths; }
                }
            }
            catch (Exception error) when (error is IOException or JsonException or InvalidOperationException or KeyNotFoundException or FormatException) { }
        }
        long size = 0; var count = 0;
        var pending = new Queue<string>(); pending.Enqueue(source);
        while (pending.TryDequeue(out var directory))
        foreach (var entry in Directory.EnumerateFileSystemEntries(directory))
        {
            var attributes = File.GetAttributes(entry);
            if (++count > 100000) throw new IOException("安装目录文件过多，无法安全备份");
            // User links remain in the installed tree. NSIS and rollback move
            // them with their user subtree, preserving link identity and targets.
            if ((attributes & FileAttributes.ReparsePoint) != 0) continue;
            var relative = Path.GetRelativePath(source, entry);
            var key = relative.Replace(Path.DirectorySeparatorChar, '/');
            if (owned != null && !owned.Contains(key) && !owned.Any(path => path.StartsWith(key + "/", StringComparison.OrdinalIgnoreCase))) continue;
            var destination = Path.Combine(target, relative);
            if ((attributes & FileAttributes.Directory) != 0) { Directory.CreateDirectory(destination); pending.Enqueue(entry); }
            else
            {
                size += new FileInfo(entry).Length;
                if (size > (4L << 30)) throw new IOException("安装目录超过允许的备份大小");
                File.Copy(entry, destination, false);
            }
        }
    }
}
