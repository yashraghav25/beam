package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

// newLogger builds beam's logger: human-readable text (or JSON) on the console and, with
// -log-file, ALSO JSON lines appended to a file that 'beam stats' can read.
//
// Why JSON in the file even when the console is text: a file is read by a program, a console by
// a person. One JSON object per line ("JSON Lines") is trivial to parse correctly; parsing
// key=value text with quoted spaces is not.
func newLogger(console io.Writer, consoleJSON bool, logFile string) (*slog.Logger, func(), error) {
	var consoleH slog.Handler = slog.NewTextHandler(console, nil)
	if consoleJSON {
		consoleH = slog.NewJSONHandler(console, nil)
	}
	if logFile == "" {
		return slog.New(consoleH), func() {}, nil
	}

	// Create the folder too: with the no-console build (-H=windowsgui) the log file is beam's ONLY
	// output, so "folder doesn't exist" would make beam exit with nobody ever seeing why.
	if err := os.MkdirAll(filepath.Dir(logFile), 0o700); err != nil {
		return nil, nil, fmt.Errorf("creating log folder: %w", err)
	}
	// Append, never truncate: running beam twice into the same file keeps both sessions.
	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("opening log file: %w", err)
	}
	h := teeHandler{consoleH, slog.NewJSONHandler(f, nil)}
	return slog.New(h), func() { f.Close() }, nil
}

// teeHandler sends every log record to several handlers, like the Unix 'tee' command.
//
// slog.Handler is a 4-method interface; implementing it yourself is how you learn what a
// logging pipeline actually does: Enabled (cheap level filter), Handle (write one record),
// WithAttrs / WithGroup (return a NEW handler with extra context; handlers are immutable).
type teeHandler []slog.Handler

func (t teeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range t {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (t teeHandler) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range t {
		if h.Enabled(ctx, r.Level) {
			// Clone: a Record shares its attribute storage, so each handler gets its own copy.
			if err := h.Handle(ctx, r.Clone()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...) // nil if there were no errors
}

func (t teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make(teeHandler, len(t))
	for i, h := range t {
		out[i] = h.WithAttrs(attrs)
	}
	return out
}

func (t teeHandler) WithGroup(name string) slog.Handler {
	out := make(teeHandler, len(t))
	for i, h := range t {
		out[i] = h.WithGroup(name)
	}
	return out
}
