package tui

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// clipboardCopyFunc is overridable in tests.
var clipboardCopyFunc = copyToClipboard

// copyToClipboard copies text using both the terminal OSC 52 escape sequence
// (which works across SSH/remote sessions and modern local terminals) and the
// platform's native clipboard binary when available.
func copyToClipboard(text string, tty io.Writer) error {
	var wroteOSC52 bool
	if tty != nil {
		encoded := base64.StdEncoding.EncodeToString([]byte(text))
		if _, err := fmt.Fprintf(tty, "\x1b]52;c;%s\x07", encoded); err == nil {
			wroteOSC52 = true
		}
	}

	nativeErr := copyNativeClipboard(text)
	if nativeErr == nil || wroteOSC52 {
		return nil
	}
	return nativeErr
}

func copyNativeClipboard(text string) error {
	var candidates [][]string
	switch runtime.GOOS {
	case "darwin":
		candidates = [][]string{{"pbcopy"}}
	default:
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			candidates = append(candidates, []string{"wl-copy"})
		}
		candidates = append(candidates,
			[]string{"xclip", "-selection", "clipboard"},
			[]string{"xsel", "--clipboard", "--input"},
			[]string{"wl-copy"},
		)
	}
	var lastErr error
	for _, argv := range candidates {
		path, err := exec.LookPath(argv[0])
		if err != nil {
			lastErr = err
			continue
		}
		cmd := exec.Command(path, argv[1:]...)
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		return fmt.Errorf("no clipboard utility found")
	}
	return lastErr
}

// osc8Link wraps label in an OSC 8 terminal hyperlink targeting target.
func osc8Link(target, label string) string {
	if target == "" {
		return label
	}
	return fmt.Sprintf("\x1b]8;;%s\x1b\\%s\x1b]8;;\x1b\\", target, label)
}
