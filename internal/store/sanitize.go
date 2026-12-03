package store

import (
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// maxNameBytes keeps names well under Windows' 255-character component limit, leaving room for
// " (123)" collision suffixes and for long download-folder paths.
const maxNameBytes = 200

// Sanitize turns a name supplied by the phone into a safe file name for Windows. It returns ""
// if nothing usable is left (the caller then picks a generated name).
//
// This is a SECURITY BOUNDARY: the name comes from the network. Every rule below blocks a way
// for a request to write somewhere it shouldn't, or to create a file Windows can't handle. The
// same rules apply on every OS, so tests on Linux check exactly what Windows will get.
func Sanitize(name string) string {
	// 1. Invalid UTF-8 can't be turned into a Windows (UTF-16) name: replace the bad bytes.
	name = strings.ToValidUTF8(name, "_")

	// 2. Keep only the last path component, treating BOTH / and \ as separators. This is what
	//    stops "..\..\Windows\win.ini" or "../../.ssh/authorized_keys" (path traversal).
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}

	// 3. Drop control characters (including NUL) and replace characters Windows forbids.
	//    The colon matters most: "notes.txt:hidden" would write an NTFS "alternate data stream",
	//    a hidden second file attached to notes.txt.
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			// drop
		case strings.ContainsRune(`<>:"|?*`, r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	name = b.String()

	// 4. Windows silently strips trailing dots and spaces ("report.pdf." becomes "report.pdf"),
	//    so two different requested names could land on one file. Trim them ourselves. This also
	//    turns "." and ".." into "".
	name = strings.TrimLeft(name, " ")
	name = strings.TrimRight(name, ". ")

	// 5. Reserved device names. "CON.txt" isn't a file on Windows: it's the console. Same for
	//    NUL.tar.gz, COM1.jpg, etc. The part before the FIRST dot is what counts.
	if isReservedDeviceName(name) {
		name = "_" + name
	}

	// 6. Length: cut the stem, keep the extension, never split a multi-byte character.
	name = truncate(name, maxNameBytes)

	return name
}

var reservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	// Windows also treats superscript digits as device numbers.
	"COM¹": true, "COM²": true, "COM³": true, "LPT¹": true, "LPT²": true, "LPT³": true,
}

func isReservedDeviceName(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	stem = strings.TrimRight(stem, " ") // "CON .txt" is the console too
	return reservedNames[strings.ToUpper(stem)]
}

// truncate shortens name to at most max bytes, keeping the extension when it's reasonably short.
func truncate(name string, max int) string {
	if len(name) <= max {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) > 20 { // a "extension" this long is really just part of the name
		ext = ""
	}
	stem := name[:len(name)-len(ext)]
	stem = stem[:max-len(ext)]
	for !utf8.ValidString(stem) { // we may have cut a multi-byte character in half
		stem = stem[:len(stem)-1]
	}
	return strings.TrimRight(stem, ". ") + ext
}
