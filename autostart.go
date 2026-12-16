package main

// Autostart (issue #27, Option B): install/uninstall an at-logon scheduled
// task that launches the ordinary in-session agent. The task runs the agent
// unelevated as the installing user with an interactive token, so pairing,
// consent and all desktop behavior are exactly those of a manual start.
//
// Supervision contract: the task starts `winpod --launcher`, and the
// launcher runs the real agent with --supervised and restarts it when it
// dies abnormally. (The scheduler's own RestartOnFailure empirically never
// fires for per-user interactive tasks, so the launcher does the job - see
// launcher.go.) When supervised, the watchdog's give-up path exits non-zero
// instead of only reporting in the console, which is what tells the
// launcher to bring the agent back. When started manually the console
// reporting behavior is unchanged - there is nobody to restart the process
// then.

import (
	"encoding/xml"
	"fmt"
	"os"
	"strings"
)

const (
	autostartTaskName = "WinPod"
	supervisedArg     = "--supervised"
)

// hasSupervisedArg reports whether the process was launched by the scheduler.
func hasSupervisedArg(args []string) bool {
	for _, a := range args {
		if a == supervisedArg {
			return true
		}
	}
	return false
}

// autostartCommand extracts install/uninstall invocations from the argument
// list, tolerating one or two leading dashes like the stdio check does.
func autostartCommand(args []string) string {
	for _, a := range args {
		switch strings.TrimLeft(a, "-") {
		case "install":
			return "install"
		case "uninstall":
			return "uninstall"
		}
	}
	return ""
}

// The task XML is generated rather than written by hand because every part of
// it - the user, the exe path, the working directory - is machine-specific.
// Field order and element names follow the TaskScheduler schema exactly;
// schtasks.exe is unforgiving about both.

type taskRegistrationInfo struct {
	Description string `xml:"Description"`
}

type taskLogonTrigger struct {
	Enabled bool   `xml:"Enabled"`
	UserID  string `xml:"UserId,omitempty"`
}

type taskTriggers struct {
	LogonTrigger taskLogonTrigger `xml:"LogonTrigger"`
}

type taskPrincipal struct {
	UserID    string `xml:"UserId"`
	LogonType string `xml:"LogonType"`
	RunLevel  string `xml:"RunLevel"`
}

type taskSettings struct {
	MultipleInstancesPolicy    string `xml:"MultipleInstancesPolicy"`
	DisallowStartIfOnBatteries bool   `xml:"DisallowStartIfOnBatteries"`
	StopIfGoingOnBatteries     bool   `xml:"StopIfGoingOnBatteries"`
	AllowHardTerminate         bool   `xml:"AllowHardTerminate"`
	StartWhenAvailable         bool   `xml:"StartWhenAvailable"`
	ExecutionTimeLimit         string `xml:"ExecutionTimeLimit"`
	Enabled                    bool   `xml:"Enabled"`
}

type taskAction struct {
	Command          string `xml:"Command"`
	Arguments        string `xml:"Arguments,omitempty"`
	WorkingDirectory string `xml:"WorkingDirectory,omitempty"`
}

type taskActions struct {
	Exec taskAction `xml:"Exec"`
}

type taskDefinition struct {
	XMLName          xml.Name             `xml:"Task"`
	XMLNS            string               `xml:"xmlns,attr"`
	RegistrationInfo taskRegistrationInfo `xml:"RegistrationInfo"`
	Triggers         taskTriggers         `xml:"Triggers"`
	Principals       struct {
		Principal taskPrincipal `xml:"Principal"`
	} `xml:"Principals"`
	Settings taskSettings `xml:"Settings"`
	Actions  taskActions  `xml:"Actions"`
}

// buildTaskXML renders the at-logon task for the given user and executable.
// The settings that matter and why:
//
//   - RunLevel LeastPrivilege: the agent must stay unelevated; HighestAvailable
//     would silently elevate split-token administrators.
//   - LogonType InteractiveToken: run in the visible user session - Session 0
//     cannot drive the desktop or show the pairing console.
//   - ExecutionTimeLimit PT0S: unlimited. The schema default is three days,
//     after which the scheduler terminates the task - fatal for an agent.
//
// RestartOnFailure is deliberately absent: empirically it never fires for
// per-user interactive tasks (verified on a live machine for crashes,
// non-zero exits and kills alike), so supervision lives in the launcher the
// task starts - writing the element here would only pretend otherwise.
func buildTaskXML(user, exePath, workDir string) ([]byte, error) {
	def := taskDefinition{
		XMLNS: "http://schemas.microsoft.com/windows/2004/02/mit/task",
		RegistrationInfo: taskRegistrationInfo{
			Description: "WinPod remote-desktop agent - starts the agent in the interactive session at logon",
		},
		Triggers: taskTriggers{
			LogonTrigger: taskLogonTrigger{Enabled: true, UserID: user},
		},
		Settings: taskSettings{
			MultipleInstancesPolicy:    "IgnoreNew",
			DisallowStartIfOnBatteries: false,
			StopIfGoingOnBatteries:     false,
			AllowHardTerminate:         true,
			StartWhenAvailable:         false,
			ExecutionTimeLimit:         "PT0S",
			Enabled:                    true,
		},
		Actions: taskActions{
			Exec: taskAction{Command: exePath, Arguments: launcherArg, WorkingDirectory: workDir},
		},
	}
	def.Principals.Principal = taskPrincipal{
		UserID:    user,
		LogonType: "InteractiveToken",
		RunLevel:  "LeastPrivilege",
	}
	body, err := xml.MarshalIndent(def, "", "  ")
	if err != nil {
		return nil, err
	}
	// schtasks /create /xml reliably reads only UTF-16; a UTF-8 file fails
	// with unhelpful errors. Encode as UTF-16LE with BOM, and fix the
	// declaration to match: Go's xml.Header claims UTF-8, and schtasks
	// refuses the mismatch ("unable to switch the encoding").
	header := strings.Replace(xml.Header, `encoding="UTF-8"`, `encoding="UTF-16"`, 1)
	return utf16LEWithBOM(header + string(body)), nil
}

// utf16LEWithBOM encodes ASCII-superset XML as UTF-16LE with a byte-order
// mark. Non-ASCII input is rare in practice (paths and usernames) but handled
// correctly by range - Go strings are UTF-8 and range yields runes. Surrogate
// pairs are needed for runes past the BMP; the encoder below covers them.
func utf16LEWithBOM(s string) []byte {
	out := make([]byte, 0, len(s)*2+2)
	out = append(out, 0xFF, 0xFE)
	for _, r := range s {
		if r > 0xFFFF {
			r -= 0x10000
			hi := 0xD800 + (r >> 10)
			lo := 0xDC00 + (r & 0x3FF)
			out = append(out, byte(hi), byte(hi>>8), byte(lo), byte(lo>>8))
		} else {
			out = append(out, byte(r), byte(r>>8))
		}
	}
	return out
}

// taskName derives the per-user scheduled task name. Task names live in a
// machine-wide namespace, so a fixed "WinPod" would let one user's install
// silently overwrite another's on a shared machine - the name carries the
// user it belongs to.
func taskName(principal string) string {
	// Strip any DOMAIN\ or MACHINE\ prefix, then neutralize characters the
	// scheduler treats as path separators in task names.
	if i := strings.LastIndex(principal, `\`); i >= 0 {
		principal = principal[i+1:]
	}
	replacer := strings.NewReplacer("/", "_", `\`, "_", ":", "_", "*", "_", "?", "_", `"`, "_", "<", "_", ">", "_", "|", "_")
	return autostartTaskName + "-" + replacer.Replace(principal)
}

// installAutostart/uninstallAutostart are platform-specific:
//   - Windows: copy the binary to a stable per-user location, register the task
//   - other platforms: report unsupported (no launchd/systemd installers yet)
var errAutostartUnsupported = fmt.Errorf("autostart install is currently supported on Windows only")

func runAutostartCommand(cmd string, stdout *os.File) error {
	switch cmd {
	case "install":
		return installAutostart(stdout)
	case "uninstall":
		return uninstallAutostart(stdout)
	}
	return fmt.Errorf("unknown autostart command %q", cmd)
}
