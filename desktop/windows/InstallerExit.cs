namespace Cage.Windows;

internal static class InstallerExit
{
    // packaging/windows/installer-exit-codes.nsh is the only copy of these values.
    internal static readonly int RegistrationIncomplete = ReadCode("CAGE_EXIT_REGISTRATION_INCOMPLETE");
    internal static readonly string RegistrationSwitch = ReadToken("CAGE_UPDATE_REGISTRATION_SWITCH");

    internal static bool PublishedWithIncompleteRegistration(int exitCode) => exitCode == RegistrationIncomplete;

    private static int ReadCode(string name)
    {
        var text = DefinedValue(name);
        if (int.TryParse(text, out var value) && value is > 0 and not 2)
            return value;
        throw new InvalidOperationException("安装退出码定义无效");
    }

    private static string ReadToken(string name)
    {
        var text = DefinedValue(name);
        if (text.Length >= 2 && text[0] == '"' && text[^1] == '"')
            text = text[1..^1];
        if (text.StartsWith('/') && !text.Contains(' ') && text != "/UPDATE" && text != "/S" && text != "/D=")
            return text;
        throw new InvalidOperationException("安装注册开关定义无效");
    }

    private static string DefinedValue(string name)
    {
        using var resource = typeof(InstallerExit).Assembly.GetManifestResourceStream("Cage.InstallerExitCodes.nsh")
            ?? throw new InvalidOperationException("缺少安装退出码定义");
        using var reader = new StreamReader(resource);
        var prefix = "!define " + name + " ";
        while (reader.ReadLine() is { } line)
        {
            var trimmed = line.Trim();
            if (trimmed.StartsWith(prefix, StringComparison.Ordinal))
                return trimmed[prefix.Length..].Trim();
        }
        throw new InvalidOperationException("缺少 " + name);
    }
}
