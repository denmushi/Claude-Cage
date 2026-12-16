using Cage.Windows;

// Issue #1539: NSIS stopped an update with application_file_in_use while another
// process held resources\runtime\qemu\qemu-system-x86_64.exe, and the update
// result only reported exit code 2. The helper now repeats the known relative
// image from the installer record without naming or guessing a process.
internal static class InstallerDiagnosticTests
{
    public static void Run()
    {
        var root = Path.Combine(Path.GetTempPath(), "cage-installer-diagnostic-" + Guid.NewGuid().ToString("N"));
        Directory.CreateDirectory(root);
        var assertions = 0;
        void Check(bool value, string message) { assertions++; if (!value) throw new Exception(message); }
        try
        {
            var record = Path.Combine(root, "update-installer.json");
            var started = DateTime.UtcNow;
            string Detail(string json, DateTime? notBefore = null)
            {
                File.WriteAllText(record, json);
                return UpdateInstaller.InstallerFailureDetail(record, notBefore ?? started);
            }
            const string qemu = @"resources\runtime\qemu\qemu-system-x86_64.exe";
            // Exactly the bytes NSIS writes, with its escaped separators and CRLF.
            foreach (var phase in new[] { "checking_destination", "rechecking_running_application" })
            {
                var detail = Detail("{\"phase\":\"" + phase + "\",\"status\":\"failed\",\"helperExit\":\"application_file_in_use\",\"busyFile\":\"resources\\\\runtime\\\\qemu\\\\qemu-system-x86_64.exe\"}\r\n");
                Check(detail.Contains(qemu, StringComparison.Ordinal), phase + " did not report the busy QEMU image: " + detail);
                Check(detail.Contains("其他程序", StringComparison.Ordinal), phase + " still only asks to stop Cage: " + detail);
                Check(!detail.Contains(root, StringComparison.OrdinalIgnoreCase) && !detail.Contains("pid", StringComparison.OrdinalIgnoreCase), "detail exposed a full path or guessed a process");
            }
            foreach (var image in UpdateInstaller.ProbedApplicationFiles)
            {
                var detail = Detail(System.Text.Json.JsonSerializer.Serialize(new { phase = "checking_destination", status = "failed", helperExit = "application_file_in_use", busyFile = image }));
                Check(detail.Contains(image, StringComparison.Ordinal), "probed image was not reported: " + image);
            }
            Check(Detail("{\"phase\":\"completing_cancelled_upgrade\",\"status\":\"failed\",\"helperExit\":\"application_file_in_use/complete:1\",\"busyFile\":\"Cage.exe\"}").Contains("Cage.exe"),
                "a failed cancellation lost the busy image");

            // Records from older installers have no busyFile: keep generic advice.
            var legacy = Detail("{\"phase\":\"checking_destination\",\"status\":\"failed\",\"helperExit\":\"application_file_in_use\"}");
            Check(legacy.Length > 0 && !legacy.Contains(@"resources\", StringComparison.Ordinal), "legacy record invented a file: " + legacy);
            // An unknown or absolute name is never echoed back.
            foreach (var busy in new[] { @"C:\\Users\\someone\\secret.exe", @"..\\outside.exe", "notepad.exe", "Cage.exe\\n" })
            {
                var detail = Detail("{\"phase\":\"checking_destination\",\"status\":\"failed\",\"helperExit\":\"application_file_in_use\",\"busyFile\":\"" + busy + "\"}");
                Check(detail.Length > 0 && !detail.Contains("secret", StringComparison.Ordinal) && !detail.Contains("outside", StringComparison.Ordinal) && !detail.Contains("notepad", StringComparison.Ordinal),
                    "unknown busy file was reported: " + detail);
            }
            // Unrelated failures and malformed, oversized or stale records add nothing.
            Check(Detail("{\"phase\":\"unpacking_application\",\"status\":\"failed\",\"helperExit\":\"unpack_files\",\"busyFile\":\"Cage.exe\"}") == "", "unrelated failure reported a busy file");
            Check(Detail("{\"phase\":\"checking_destination\",\"helperExit\":\"application_file_in_use\",\"busyFile\":\"resources\\runtime") == "", "malformed record was used");
            Check(Detail("[]") == "", "non-object record was used");
            Check(Detail("{\"helperExit\":\"application_file_in_use\",\"busyFile\":\"Cage.exe\",\"pad\":\"" + new string('x', 16384) + "\"}") == "", "oversized record was read");
            Check(Detail("{\"helperExit\":\"application_file_in_use\",\"busyFile\":\"Cage.exe\"}", DateTime.UtcNow.AddMinutes(5)) == "", "stale record from an earlier setup was used");
            File.Delete(record);
            Check(UpdateInstaller.InstallerFailureDetail(record, started) == "", "missing record produced a detail");

            // The installer may still hold its record open when the helper looks.
            File.WriteAllText(record, "{\"helperExit\":\"application_file_in_use\",\"busyFile\":\"Cage.exe\"}");
            using (new FileStream(record, FileMode.Open, FileAccess.ReadWrite, FileShare.None))
                Check(!OperatingSystem.IsWindows() || UpdateInstaller.InstallerFailureDetail(record, started) == "", "an unreadable record threw instead of being skipped");
        }
        finally { Directory.Delete(root, true); }
        Console.WriteLine($"Installer busy-file diagnostics: {assertions} assertions passed.");
    }
}
