package windows

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The installer and UpdateInstaller share one exit code. Exit 2 rolls an
// automatic update back; this code means the new files stay and registration
// did not finish.
func TestUpdateKeepsFilesWhenRegistrationIsIncomplete(t *testing.T) {
	codes, err := os.ReadFile("installer-exit-codes.nsh")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^!define CAGE_EXIT_REGISTRATION_INCOMPLETE (\d+)\s*$`).FindStringSubmatch(string(codes))
	if match == nil {
		t.Fatal("installer-exit-codes.nsh does not define one registration exit code")
	}
	code, err := strconv.Atoi(match[1])
	if err != nil || code == 0 || code == 2 {
		t.Fatalf("registration exit code %q collides with success or rollback", match[1])
	}

	script, err := os.ReadFile("Cage.nsi")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), `!include "installer-exit-codes.nsh"`) {
		t.Fatal("the installer does not compile the shared exit code")
	}
	section := sectionBody(t, string(script), `Section "Cage" Main`)
	registration := strings.Index(section, `InstallPhase "registering_installation"`)
	if registration < 0 {
		t.Fatal("missing registering_installation")
	}
	switchMatch := regexp.MustCompile(`(?m)^!define CAGE_UPDATE_REGISTRATION_SWITCH "(/[^"\s]+)"\s*$`).FindStringSubmatch(string(codes))
	if switchMatch == nil || switchMatch[1] == "/UPDATE" || switchMatch[1] == "/S" {
		t.Fatal("installer-exit-codes.nsh does not define the helper registration switch")
	}
	options, err := os.ReadFile("CageInstallerOptions.nsh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(options), `$5 == "${CAGE_UPDATE_REGISTRATION_SWITCH}"`) {
		t.Fatal("the installer does not recognize the shared registration switch")
	}

	reg := section[registration:]
	update := strings.Index(reg, `$UpdateMode == 1`)
	known := strings.Index(reg, `$RegistrationResultKnown == 1`)
	shared := strings.Index(reg, `SetErrorLevel ${CAGE_EXIT_REGISTRATION_INCOMPLETE}`)
	legacy := strings.Index(reg, "SetErrorLevel 0")
	fresh := strings.Index(reg, "SetErrorLevel 2")
	abort := strings.Index(reg, `Abort "$(CageSetupRegistration)"`)
	if update < 0 || known < update || shared < known || legacy < shared || fresh < legacy || abort < fresh {
		t.Fatal("only an opted-in /UPDATE may exit with the shared code; an older helper must still see exit 0, and a first install must exit 2")
	}

	updater, err := os.ReadFile("../../desktop/windows/UpdateInstaller.cs")
	if err != nil {
		t.Fatal(err)
	}
	text := string(updater)
	if !strings.Contains(text, "InstallerExit.RegistrationSwitch") {
		t.Fatal("the updater does not tell the installer that it understands the registration exit code")
	}
	accept := strings.Index(text, "InstallerExit.PublishedWithIncompleteRegistration(installer.ExitCode)")
	reject := strings.Index(text, `throw new IOException($"Windows 安装程序未完成安装（退出码 {installer.ExitCode}）" +`)
	if accept < 0 || reject < accept || !strings.Contains(text[accept:reject], "!registrationIncomplete") {
		t.Fatal("UpdateInstaller must keep a published update when registration is incomplete and still roll back every other installer failure")
	}

	for _, project := range []string{
		"../../desktop/windows/Cage.Windows.csproj",
		"../../desktop/windows.update-tests/UpdateFlow.csproj",
		"../../desktop/windows.tests/Cage.Windows.Tests.csproj",
	} {
		body, err := os.ReadFile(project)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), `installer-exit-codes.nsh" LogicalName="Cage.InstallerExitCodes.nsh"`) {
			t.Fatalf("%s does not embed the shared exit code", project)
		}
	}
}
