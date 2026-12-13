package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// notifier shows a desktop notification.
type notifier func(title, body string) error

// windowsToast shows a toast with Windows' built-in notification API, taking
// the text from the environment so it is never parsed as PowerShell. Toasts
// need a registered app ID, so it borrows PowerShell's.
const windowsToast = `
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null
$xml = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)
$text = $xml.GetElementsByTagName('text')
$text.Item(0).AppendChild($xml.CreateTextNode($env:GHSTAT_TITLE)) > $null
$text.Item(1).AppendChild($xml.CreateTextNode($env:GHSTAT_BODY)) > $null
$app = '{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe'
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier($app).Show([Windows.UI.Notifications.ToastNotification]::new($xml))
`

// notifyCommand is the command that shows a notification on goos. Title
// and body are passed as arguments or environment, never as script.
func notifyCommand(goos, title, body string) (*exec.Cmd, error) {
	switch goos {
	case "darwin":
		return exec.Command("osascript",
			"-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run",
			title, body), nil
	case "windows":
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", windowsToast)
		cmd.Env = append(os.Environ(), "GHSTAT_TITLE="+title, "GHSTAT_BODY="+body)
		return cmd, nil
	}
	path, err := exec.LookPath("notify-send")
	if err != nil {
		return nil, fmt.Errorf("notify-send not found; install libnotify to get notifications")
	}
	return exec.Command(path, "--app-name=ghstat", title, body), nil
}

// desktopNotify shows a notification on this system.
func desktopNotify(title, body string) error {
	cmd, err := notifyCommand(runtime.GOOS, title, body)
	if err != nil {
		return err
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("notification: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// change is a check that finished, or failed, between two fetches.
type change struct {
	repo  string // label
	check Check
	from  state
}

// changes lists the checks of next that have newly failed or passed since
// prev: a change into failed or passed, or a newer run (another URL) that
// failed again, say after a re-run. Checks new in next are left out (they
// were not being watched), as is everything on a first fetch.
func changes(prev, next []RepoStatus) []change {
	old := map[string]Check{}
	for _, s := range prev {
		for _, c := range s.Checks {
			old[s.Name+"@"+s.Branch+"#"+c.Source+c.Name] = c
		}
	}
	var out []change
	for _, s := range next {
		for _, c := range s.Checks {
			was, ok := old[s.Name+"@"+s.Branch+"#"+c.Source+c.Name]
			st := c.State()
			if !ok || st != stateFailed && st != statePassed {
				continue
			}
			if was.State() != st || st == stateFailed && c.URL != "" && c.URL != was.URL {
				out = append(out, change{s.Label(), c, was.State()})
			}
		}
	}
	return out
}

// changeNotice is one notification for a refresh's changes, failures first.
func changeNotice(cs []change) (title, body string) {
	var failed, passed []string
	for _, c := range cs {
		line := c.repo + ": " + c.check.Name
		if c.check.State() == stateFailed {
			failed = append(failed, "✗ "+line)
		} else {
			passed = append(passed, "✓ "+line)
		}
	}
	var parts []string
	if len(failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", len(failed)))
	}
	if len(passed) > 0 {
		parts = append(parts, fmt.Sprintf("%d passed", len(passed)))
	}
	lines := append(failed, passed...)
	if len(lines) > 6 {
		lines = append(lines[:5], fmt.Sprintf("and %d more", len(lines)-5))
	}
	return "ghstat: " + strings.Join(parts, ", "), strings.Join(lines, "\n")
}
