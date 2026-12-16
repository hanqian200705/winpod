package main

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func decodeUTF16LE(t *testing.T, b []byte) string {
	t.Helper()
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xFE {
		t.Fatalf("missing UTF-16LE BOM: % x", b[:min(4, len(b))])
	}
	u := make([]uint16, 0, len(b)/2)
	for i := 2; i+1 < len(b); i += 2 {
		u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
	}
	return string(utf16.Decode(u))
}

func TestBuildTaskXMLKeySettings(t *testing.T) {
	raw, err := buildTaskXML(`DESKTOP-1\owner`, `C:\Users\owner\AppData\Local\Programs\WinPod\winpod.exe`, `C:\Users\owner\AppData\Local\Programs\WinPod`)
	if err != nil {
		t.Fatal(err)
	}
	xmlText := decodeUTF16LE(t, raw)
	for _, want := range []string{
		`<UserId>DESKTOP-1\owner</UserId>`,
		`<LogonType>InteractiveToken</LogonType>`,
		`<RunLevel>LeastPrivilege</RunLevel>`,
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`,
		`<Command>C:\Users\owner\AppData\Local\Programs\WinPod\winpod.exe</Command>`,
		`<Arguments>--launcher</Arguments>`,
		`<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>`,
	} {
		if !strings.Contains(xmlText, want) {
			t.Errorf("task XML missing %s", want)
		}
	}
	// Elevation is the one thing the XML must never ask for.
	if strings.Contains(xmlText, "HighestAvailable") {
		t.Error("task XML must never request elevation")
	}
}

func TestBuildTaskXMLEscapesUser(t *testing.T) {
	// User names with XML metacharacters are exotic but legal on Windows;
	// a broken XML here would fail schtasks with a useless error.
	raw, err := buildTaskXML(`MACHINE\<weird&user>`, `C:\p\winpod.exe`, `C:\p`)
	if err != nil {
		t.Fatal(err)
	}
	xmlText := decodeUTF16LE(t, raw)
	if !strings.Contains(xmlText, `MACHINE\&lt;weird&amp;user&gt;`) {
		t.Error("user name not XML-escaped in task definition")
	}
}

func TestUTF16LESurrogatePairs(t *testing.T) {
	// Non-BMP characters (emoji in a host or user name) need surrogate
	// pairs, not truncation.
	in := "winpod-\U0001F427-path"
	out := decodeUTF16LE(t, utf16LEWithBOM(in))
	// strip the xml.Header-free payload comparison: decode starts after BOM
	if !strings.HasSuffix(out, "-path") || !strings.Contains(out, "\U0001F427") {
		t.Errorf("surrogate pair round-trip broken: %q", out)
	}
}

func TestAutostartCommandParsing(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"install"}, "install"},
		{[]string{"--install"}, "install"},
		{[]string{"-uninstall"}, "uninstall"},
		{[]string{"--supervised"}, ""},
		{[]string{}, ""},
		{[]string{"stdio"}, ""},
	}
	for _, c := range cases {
		if got := autostartCommand(c.args); got != c.want {
			t.Errorf("autostartCommand(%v) = %q, want %q", c.args, got, c.want)
		}
	}
}

func TestHasSupervisedArg(t *testing.T) {
	if !hasSupervisedArg([]string{"--supervised"}) {
		t.Error("supervised arg not detected")
	}
	if hasSupervisedArg([]string{"--install"}) || hasSupervisedArg(nil) {
		t.Error("supervised false positive")
	}
}

func TestTaskNameDerivesPerUser(t *testing.T) {
	if got := taskName(`MACHINE\owner`); got != "WinPod-owner" {
		t.Errorf("taskName machine prefix: got %q", got)
	}
	if got := taskName(`DOMAIN\user.name`); got != "WinPod-user.name" {
		t.Errorf("taskName domain prefix: got %q", got)
	}
	// Two users on one machine must never collide.
	if taskName(`MACHINE\alice`) == taskName(`MACHINE\bob`) {
		t.Error("taskName collision between users")
	}
}
