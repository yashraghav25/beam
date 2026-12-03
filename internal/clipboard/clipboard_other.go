//go:build !windows

package clipboard

// NewSystem has no real implementation outside Windows. The build tag above means this file
// is compiled everywhere EXCEPT Windows, and clipboard_windows.go only ON Windows, so exactly
// one NewSystem exists in every build.
func NewSystem() (System, error) {
	return nil, ErrUnsupported
}
