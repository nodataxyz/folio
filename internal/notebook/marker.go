package notebook

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// homePrefix starts the folder a marker names: it is written from home, so it
// means the same folder on every machine.
const homePrefix = "~/"

// parseMarker returns the folder a store notebook's marker names, symlinks
// resolved; "" for an empty marker, whose notebook serves the folder its
// layout gives.
func (e Env) parseMarker(marker string) (string, error) {
	line := strings.TrimSpace(marker)
	if line == "" {
		return "", nil
	}
	rel, fromHome := strings.CutPrefix(line, homePrefix)
	if !fromHome || strings.ContainsAny(rel, "\r\n") || !filepath.IsLocal(rel) || filepath.Clean(rel) == "." {
		return "", fmt.Errorf("marker %q names no folder: want one line, %s<folder>", line, homePrefix)
	}
	return physical(filepath.Join(e.Home, rel)), nil
}

// formatMarker returns the marker naming folder, the inverse of parseMarker.
func (e Env) formatMarker(folder string) (string, error) {
	parts := e.homeParts(folder)
	marker := homePrefix + filepath.Join(parts...) + "\n"
	if parsed, err := e.parseMarker(marker); len(parts) == 0 || err != nil || parsed != folder {
		return "", fmt.Errorf("a store notebook cannot name %q: not a plain path below ~", folder)
	}
	return marker, nil
}

// namedFolder returns the folder notebook's marker names, "" for none: an
// empty marker, or no notebook there.
func (e Env) namedFolder(notebook string) (string, error) {
	marker, err := os.ReadFile(filepath.Join(notebook, NotebookMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	folder, err := e.parseMarker(string(marker))
	if err != nil {
		return "", fmt.Errorf("%s: %w", notebook, err)
	}
	return folder, nil
}

// naming maps each folder named by a marker to the store notebooks naming it.
type naming map[string][]string

// readNaming reads the markers of every store's notebooks. A marker that cannot be read is left to Check: it must not break
// the lookup of every other folder.
func (e Env) readNaming() naming {
	named := naming{}
	stores, _ := e.Stores()
	for _, store := range stores {
		for _, notebook := range Notebooks(store) {
			if folder, err := e.namedFolder(notebook); err == nil && folder != "" {
				named[folder] = append(named[folder], notebook)
			}
		}
	}
	return named
}

// isWithin reports whether path is root or lies below it.
func isWithin(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

// notebook returns the one notebook naming folder, "" for none; several
// are a clash, an error: folio never guesses which one is meant.
func (n naming) notebook(folder string) (string, error) {
	switch notebooks := n[folder]; len(notebooks) {
	case 0:
		return "", nil
	case 1:
		return notebooks[0], nil
	default:
		return "", fmt.Errorf("%s all name %s: clash, keep one (folio check)", strings.Join(notebooks, " and "), folder)
	}
}

// writeMarker makes dir a notebook with marker as its marker.
func writeMarker(dir, marker string) error {
	return os.WriteFile(filepath.Join(dir, NotebookMarker), []byte(marker), 0o644)
}
