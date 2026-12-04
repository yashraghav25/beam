//go:build !(windows && (amd64 || arm64))

package tray

// Tray does nothing outside 64-bit Windows; Start always reports ErrUnsupported.
type Tray struct{}

func Start(Options) (*Tray, error) { return nil, ErrUnsupported }

func (*Tray) Notify(title, body, path string) {}

func (*Tray) Close() {}
