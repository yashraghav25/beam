package server

import "fmt"

// Notifier shows the user what just arrived (v1.4: a Windows notification from the tray icon).
//
// Notify MUST NOT block: it's called from request handlers, and a slow notification must never
// delay the phone's response. The tray implementation just queues the notice.
type Notifier interface {
	// Notify shows a notice. path, if not empty, is a file to reveal when the notice is clicked.
	Notify(title, body, path string)
}

type noopNotifier struct{}

func (noopNotifier) Notify(string, string, string) {}

// Notices deliberately never include the text that was shared. Windows keeps notifications in
// its notification history (Win+N), which would be one more copy of your text outside beam's
// control, exactly what M3's sensitive mode works to avoid. A size is enough to confirm it worked.

func (s *Server) noticeTextCopied(chars int, sensitive bool) {
	if sensitive {
		s.notify.Notify("beam: secret copied", "Paste it now. It's kept out of clipboard history and cleared in 30 s.", "")
		return
	}
	s.notify.Notify("beam: text copied", fmt.Sprintf("%d characters on the clipboard. Press Ctrl+V to paste.", chars), "")
}

func (s *Server) noticeFileSaved(name, path string, size int64) {
	s.notify.Notify("beam: file saved", fmt.Sprintf("%s (%s). Click to show it.", name, humanSize(size)), path)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}
