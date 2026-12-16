package windows

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Issue #488: a silent installer that reached the NSIS script exited 2 with
// {"phase":"unpacking_application","status":"failed","helperExit":""}.
// NSIS 3.13's File instruction returns EXEC_ERROR on a hard failure and does
// not continue, so a check placed after File /r cannot see that abort.
// WriteUninstaller only sets the error flag and does continue. The two steps
// have to be marked before each instruction, and a silent run without
// /DIAGNOSTICS= still has to leave the same JSON record.
func TestSilentInstallerDistinguishesUnpackFromUninstaller(t *testing.T) {
	source, err := os.ReadFile("Cage.nsi")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	diagnostic := functionBody(t, text, "WriteInstallDiagnostic")
	uninstall := functionBody(t, text, "un.WriteInstallDiagnostic")
	if strings.Contains(uninstall, "Cage-setup-diagnostics.json") {
		t.Fatal("uninstall diagnostics are outside this installer change")
	}
	chosen := strings.Index(diagnostic, "$DiagnosticFile")
	silent := strings.Index(diagnostic, "${Silent}")
	fallback := strings.Index(diagnostic, `$TEMP\Cage-setup-diagnostics.json`)
	if chosen < 0 || silent < 0 || fallback < 0 || chosen > silent || silent > fallback {
		t.Fatal("silent setup without /DIAGNOSTICS= does not keep the same JSON record under TEMP")
	}
	if !strings.Contains(diagnostic, `{"phase":"$InstallPhase","status":"$InstallOutcome","helperExit":"$HelperExit"}`) {
		t.Fatal("diagnostic record no longer reports phase, status, and helperExit")
	}

	section := sectionBody(t, text, `Section "Cage" Main`)
	unpack := strings.Index(section, `StrCpy $HelperExit "unpack_files"`)
	fileWindows := strings.Index(section, `File /r "${APP_DIR}\*"`)
	fileUnix := strings.Index(section, `File /r "${APP_DIR}/*"`)
	uninstaller := strings.Index(section, `StrCpy $HelperExit "write_uninstaller"`)
	write := strings.Index(section, `WriteUninstaller "$StageDir\Uninstall.exe"`)
	if unpack < 0 || fileWindows < 0 || fileUnix < 0 || uninstaller < 0 || write < 0 {
		t.Fatal("payload extraction and WriteUninstaller are not marked as separate steps")
	}
	if !(unpack < fileWindows && fileWindows < fileUnix && fileUnix < uninstaller && uninstaller < write) {
		t.Fatal("unpack_files must be recorded before File /r, and write_uninstaller only after that copy returns")
	}
	aborts := strings.Count(section, `Abort "$(CageSetupUnpack)"`)
	if aborts != 2 {
		t.Fatalf("each step needs its own unpack failure abort, got %d", aborts)
	}
	firstAbort := strings.Index(section, `Abort "$(CageSetupUnpack)"`)
	if firstAbort < fileUnix || firstAbort > uninstaller {
		t.Fatal("the extraction error check must sit between File /r and the uninstaller step")
	}
	secondAbort := strings.LastIndex(section, `Abort "$(CageSetupUnpack)"`)
	if secondAbort < write {
		t.Fatal("WriteUninstaller failure must abort on its own")
	}
	if strings.Contains(section[write:secondAbort], `File /r`) {
		t.Fatal("the uninstaller check still covers payload extraction")
	}
	next := strings.Index(section, `InstallPhase "detecting_webview_runtime"`)
	if next < secondAbort || !strings.Contains(section[secondAbort:next], `StrCpy $HelperExit ""`) {
		t.Fatal("a successful uninstaller write must not leave that step on later phases")
	}
}

// #1646: the isolated Windows installer fixture checks the actual error codes.
// Keep that result in the real installer's silent diagnostic, before Abort.
func TestInstallerReportsStagingFailure(t *testing.T) {
	source, err := os.ReadFile("Cage.nsi")
	if err != nil {
		t.Fatal(err)
	}
	main := sectionBody(t, string(source), `Section "Cage" Main`)
	_, main, ok := strings.Cut(main, `InstallPhase "creating_staging_directory"`)
	failure, _, abort := strings.Cut(main, `Abort "$(CageSetupStage) ($CageStageError)"`)
	if !ok || !abort || !strings.Contains(failure, `StrCpy $HelperExit "cannot_create_staging_directory/$CageStageError"`) ||
		!strings.Contains(failure, "SetErrorLevel 2") {
		t.Fatal("staging failure must exit 2 and pass the failed Win32 step and error to the diagnostic")
	}
}

// Issue #1617: a silent install whose HKCU Uninstall parent is read-only
// still exited 0 with {"phase":"completed","status":"success","helperExit":"0"}.
// WriteRegStr only sets the error flag, and the terminal registration exit
// code was discarded. Files stay in place; the diagnostic must name the
// registration failure instead of reporting overall success.
func TestRegistrationFailureIsNotReportedAsSuccess(t *testing.T) {
	source, err := os.ReadFile("Cage.nsi")
	if err != nil {
		t.Fatal(err)
	}
	section := sectionBody(t, string(source), `Section "Cage" Main`)
	phase := strings.Index(section, `InstallPhase "registering_installation"`)
	completed := strings.Index(section, `InstallPhase "completed"`)
	if phase < 0 || completed < phase {
		t.Fatal("registering_installation must run and must not be the completed phase")
	}
	reg := section[phase:completed]
	writeLoc := strings.Index(reg, `WriteRegStr HKCU "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"`)
	readLoc := strings.Index(reg, `ReadRegStr $1 HKCU "${UNINSTALL_KEY}" "InstallLocation"`)
	mismatch := strings.Index(reg, `$1 != "$INSTDIR"`)
	helper := strings.Index(reg, `-Action Register'`)
	pop := strings.Index(reg, "Pop $0")
	saved := strings.Index(reg, "StrCpy $R1 $0")
	terminalCheck := strings.Index(reg, "$R1 != 0")
	reasonRegistry := strings.Index(reg, `StrCpy $HelperExit "install_location"`)
	reasonShortcut := strings.Index(reg, `StrCpy $HelperExit "shortcut_preferences"`)
	reasonTerminal := strings.Index(reg, `terminal_path:$R1`)
	failed := strings.Index(reg, `StrCpy $InstallOutcome "failed"`)
	abort := strings.Index(reg, `Abort "$(CageSetupRegistration)"`)
	updateMode := strings.Index(reg, `$UpdateMode == 1`)
	knownHelper := strings.Index(reg, `$RegistrationResultKnown == 1`)
	updateLevel := strings.Index(reg, `SetErrorLevel ${CAGE_EXIT_REGISTRATION_INCOMPLETE}`)
	legacyLevel := strings.Index(reg, "SetErrorLevel 0")
	level := strings.Index(reg, "SetErrorLevel 2")
	language := strings.Index(reg, "interface-language")
	shortcutWrite := strings.Index(reg, `WriteRegDWORD HKCU "${UNINSTALL_KEY}" "DesktopShortcut"`)
	if writeLoc < 0 || readLoc < writeLoc || mismatch < readLoc || helper < mismatch {
		t.Fatal("InstallLocation must be read back after it is written and before PATH registration")
	}
	if pop < helper || saved < pop || terminalCheck < saved || language < terminalCheck {
		t.Fatal("terminal registration exit code must be checked before the language helper overwrites it")
	}
	if reasonRegistry < 0 || reasonShortcut < reasonRegistry || reasonTerminal < reasonShortcut || failed < reasonTerminal || level < failed || abort < level {
		t.Fatal("registration failure must record install_location, shortcut_preferences and terminal_path, mark the outcome failed, and exit non-zero before abort")
	}
	if shortcutWrite < 0 || shortcutWrite > reasonShortcut || strings.Contains(reg[shortcutWrite:reasonShortcut], `StrCpy $R0 1`) {
		t.Fatal("shortcut value writes must not be recorded as an InstallLocation failure")
	}
	if updateMode < 0 || knownHelper < updateMode || updateLevel < knownHelper || legacyLevel < updateLevel || level < legacyLevel || abort < level {
		t.Fatal("only a helper that opts in may receive the shared registration code; an older /UPDATE exits 0 and a first install still exits 2")
	}
	failPath := reg[reasonRegistry:abort]
	if strings.Contains(failPath, "RMDir") || strings.Contains(failPath, `Delete "$INSTDIR`) {
		t.Fatal("registration failure must leave the published files in place")
	}
	if strings.Contains(failPath, `InstallPhase "completed"`) || strings.Index(failPath, `StrCpy $InstallOutcome "failed"`) > legacyLevel-reasonRegistry {
		t.Fatal("registration failure must record the failed diagnostic before choosing an exit code")
	}
	successLevel := strings.LastIndex(section, "SetErrorLevel 0")
	if successLevel < completed {
		t.Fatal("a completed registration is no longer the path that exits 0")
	}

	languages, err := os.ReadFile("CageInstallerLanguages.nsh")
	if err != nil {
		t.Fatal(err)
	}
	langText := string(languages)
	for _, lang := range []string{
		"SIMPCHINESE", "TRADCHINESE", "RUSSIAN", "ARABIC", "FARSI", "KOREAN",
		"SPANISH", "BURMESE", "BELARUSIAN", "PASHTO", "DARI", "AMHARIC",
		"SOMALI", "TIGRINYA", "FRENCH",
	} {
		if !strings.Contains(langText, "LangString CageSetupRegistration ${LANG_"+lang+"}") {
			t.Fatalf("missing CageSetupRegistration for %s", lang)
		}
	}
}

// Issue #1539: an update to 0.2.5 stopped at checking_destination with
// application_file_in_use while another process held the bundled
// resources\runtime\qemu\qemu-system-x86_64.exe. Cage's VMs were already
// stopped, yet the only advice was to stop Cage. The record and the abort text
// now name the known relative image; the probe cannot identify an owner, so no
// process is named, and the three-field record is unchanged otherwise.
func TestBusyApplicationImageIsReported(t *testing.T) {
	source, err := os.ReadFile("Cage.nsi")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	if !strings.Contains(text, "\nVar BusyImageJson\n") {
		t.Fatal("missing the JSON spelling of the busy image")
	}
	if strings.Index(text, "\nVar BusyImageJson\n") > strings.Index(text, `!include "CageInstallerLanguages.nsh"`) {
		t.Fatal("busy image variables must exist before the language strings that use them")
	}

	probe := macroBody(t, text, "ProbeStopped FILE")
	if !strings.Contains(probe, `!searchreplace CAGE_BUSY_IMAGE_JSON "${FILE}" "\" "\\"`) ||
		!strings.Contains(probe, `StrCpy $BusyImageJson "${CAGE_BUSY_IMAGE_JSON}"`) ||
		!strings.Contains(probe, `StrCpy $BusyImage "${FILE}"`) {
		t.Fatal("ProbeStopped does not keep a JSON-escaped copy of the busy relative image")
	}
	for _, forbidden := range []string{"OpenProcess", "TerminateProcess", "EnumProcesses", "taskkill", "Restart Manager", "RmGetList"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("installer must not enumerate or stop other processes (%s)", forbidden)
		}
	}
	for _, name := range []string{"CheckStopped FILE", "ProbeApplicationStopped"} {
		body := macroBody(t, text, name)
		reset := strings.Index(body, `StrCpy $BusyImageJson ""`)
		first := strings.Index(body, "!insertmacro ProbeStopped")
		if reset < 0 || first < 0 || reset > first {
			t.Fatalf("%s must clear the previous busy image before probing", name)
		}
	}
	check := macroBody(t, text, "CheckStopped FILE")
	if !strings.Contains(check, "!ifdef __UNINSTALL__\n    ; un.onInit has no failure callback after Abort; record the busy file here.\n    StrCpy $InstallOutcome \"failed\"\n    Call un.WriteInstallDiagnostic\n!endif") {
		t.Fatal("the uninstaller does not record the busy image before its onInit abort")
	}
	if !strings.Contains(check, `Abort "$(CageSetupStop)"`) || !strings.Contains(check, `StrCpy $HelperExit "application_file_in_use"`) {
		t.Fatal("CheckStopped changed its helperExit or still allows replacement of a busy image")
	}

	images := probedImages(t, macroBody(t, text, "ProbeApplicationStopped"))
	if len(images) != 4 || images[3] != `resources\runtime\qemu\qemu-system-x86_64.exe` {
		t.Fatalf("unexpected probed images %q", images)
	}
	for _, image := range images {
		if strings.ContainsAny(image, "\":/$\r\n\t") || strings.HasPrefix(image, `\`) || strings.Contains(image, "..") {
			t.Fatalf("%q is not a plain relative application path", image)
		}
		if !strings.Contains(text, `!insertmacro CheckStopped "`+image+`"`) {
			t.Fatalf("%q is rechecked but not checked at checking_destination", image)
		}
	}
	updater, err := os.ReadFile("../../desktop/windows/UpdateInstaller.cs")
	if err != nil {
		t.Fatal(err)
	}
	for _, image := range images {
		literal := `"` + image + `"`
		if strings.Contains(image, `\`) {
			literal = `@"` + image + `"`
		}
		if !strings.Contains(string(updater), literal) {
			t.Fatalf("UpdateInstaller.ProbedApplicationFiles does not accept %q", image)
		}
	}

	busy := `{"phase":"$InstallPhase","status":"$InstallOutcome","helperExit":"$HelperExit","busyFile":"$BusyImageJson"}`
	plain := `{"phase":"$InstallPhase","status":"$InstallOutcome","helperExit":"$HelperExit"}`
	for _, name := range []string{"WriteInstallDiagnostic", "un.WriteInstallDiagnostic"} {
		body := functionBody(t, text, name)
		guard := strings.Index(body, `${If} $BusyImageJson != ""`)
		withFile := strings.Index(body, busy)
		without := strings.Index(body, plain)
		if guard < 0 || withFile < guard || without < withFile {
			t.Fatalf("%s must add busyFile only while an image is busy and keep the plain record otherwise", name)
		}
	}
	// NSIS substitutes the variables verbatim; the result must stay valid JSON
	// and decode back to the relative Windows path.
	for _, image := range images {
		escaped := strings.ReplaceAll(image, `\`, `\\`)
		for _, helperExit := range []string{"application_file_in_use", "application_file_in_use/complete:1"} {
			record := strings.NewReplacer("$InstallPhase", "rechecking_running_application", "$InstallOutcome", "failed",
				"$HelperExit", helperExit, "$BusyImageJson", escaped).Replace(busy)
			var decoded map[string]string
			if err := json.Unmarshal([]byte(record), &decoded); err != nil {
				t.Fatalf("record for %q is not JSON: %v", image, err)
			}
			if decoded["busyFile"] != image || decoded["helperExit"] != helperExit || decoded["phase"] != "rechecking_running_application" || decoded["status"] != "failed" || len(decoded) != 4 {
				t.Fatalf("record for %q decoded as %v", image, decoded)
			}
			if len(record)+2 > 16384 {
				t.Fatal("record exceeds the consumer byte limit")
			}
		}
	}

	section := sectionBody(t, text, `Section "Cage" Main`)
	recheck := strings.Index(section, `!insertmacro InstallPhase "rechecking_running_application"`)
	probeAgain := strings.Index(section, "!insertmacro ProbeApplicationStopped")
	inUse := strings.Index(section, `StrCpy $HelperExit "application_file_in_use"`)
	if inUse < 0 {
		t.Fatal("rechecking_running_application no longer reports application_file_in_use")
	}
	written := strings.Index(section[inUse:], "Call WriteInstallDiagnostic")
	finish := strings.Index(section[inUse:], "Call FinishCancelledUpgrade")
	abort := strings.Index(section[inUse:], `Abort "$(CageSetupStop)"`)
	if recheck < 0 || probeAgain < recheck || inUse < probeAgain || written < 0 || finish < written || abort < finish {
		t.Fatal("rechecking_running_application must record the busy image before cancelling the upgrade")
	}
	destination := strings.Index(section, `!insertmacro InstallPhase "checking_destination"`)
	if destination < 0 || !strings.Contains(section[destination:], "Call CheckDestination") {
		t.Fatal("checking_destination no longer runs CheckDestination")
	}

	languages, err := os.ReadFile("CageInstallerLanguages.nsh")
	if err != nil {
		t.Fatal(err)
	}
	stops := 0
	for _, line := range strings.Split(string(languages), "\n") {
		if strings.HasPrefix(line, "LangString CageSetupStop ") {
			stops++
			if strings.Count(line, "$BusyImage") != 1 || !strings.Contains(line, "Cage") {
				t.Fatalf("CageSetupStop must name the busy image once: %s", line)
			}
		}
	}
	// Counts both MUI_LANGUAGE and MUI_LANGUAGEEX.
	if count := strings.Count(string(languages), "!insertmacro MUI_LANGUAGE"); stops != count {
		t.Fatalf("CageSetupStop has %d translations for %d languages", stops, count)
	}
}

func macroBody(t *testing.T, text, name string) string {
	t.Helper()
	marker := "!macro " + name + "\n"
	start := strings.Index(text, marker)
	if start < 0 {
		t.Fatalf("missing %s", strings.TrimSpace(marker))
	}
	rest := text[start:]
	end := strings.Index(rest, "\n!macroend")
	if end < 0 {
		t.Fatalf("%s has no !macroend", name)
	}
	return rest[:end]
}

func probedImages(t *testing.T, body string) []string {
	t.Helper()
	var images []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, `!insertmacro ProbeStopped "`); ok {
			images = append(images, strings.TrimSuffix(rest, `"`))
		}
	}
	return images
}

func functionBody(t *testing.T, text, name string) string {
	t.Helper()
	marker := "Function " + name + "\n"
	start := strings.Index(text, marker)
	if start < 0 {
		t.Fatalf("missing %s", strings.TrimSpace(marker))
	}
	rest := text[start:]
	end := strings.Index(rest, "\nFunctionEnd")
	if end < 0 {
		t.Fatalf("%s has no FunctionEnd", name)
	}
	return rest[:end]
}

func sectionBody(t *testing.T, text, name string) string {
	t.Helper()
	start := strings.Index(text, name+"\n")
	if start < 0 {
		t.Fatalf("missing %s", name)
	}
	rest := text[start:]
	end := strings.Index(rest, "\nSectionEnd")
	if end < 0 {
		t.Fatalf("%s has no SectionEnd", name)
	}
	return rest[:end]
}
