package notebook

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/nodataxyz/folio/internal/gitcmd"
)

// errNothingToMove means neither a folder nor a notebook is left to move.
var errNothingToMove = errors.New("no notebook to move")

// Move moves folder oldPath to newPath together with its store notebook, and
// returns what it did. When the folder was already moved by hand (oldPath
// gone, newPath present), it moves only the notebook. A local notes/ travels
// inside its folder. A notebook naming a folder inside oldPath does not
// follow: the last lines returned are the commands that move it.
func (e Env) Move(oldPath, newPath string) ([]string, error) {
	oldPath, err := absolutePath(oldPath)
	if err != nil {
		return nil, err
	}
	newPath, err = absolutePath(newPath)
	if err != nil {
		return nil, err
	}
	done, err := e.moveOne(oldPath, newPath)
	if err != nil && !errors.Is(err, errNothingToMove) {
		return done, err
	}
	naming := e.readNaming()
	for _, folder := range slices.Sorted(maps.Keys(naming)) {
		if folder == oldPath || !isWithin(folder, oldPath) {
			continue
		}
		rel, _ := filepath.Rel(oldPath, folder)
		if moved := filepath.Join(newPath, rel); exists(moved) {
			done = append(done, fmt.Sprintf("a notebook still names %s: folio mv %s %s", folder, quote(folder), quote(moved)))
		}
	}
	if len(done) == 0 {
		return nil, err
	}
	return done, nil
}

// quote quotes path for a shell when it needs it; the placeholder <host> of a
// message does not count.
func quote(path string) string {
	isPlain := func(char rune) bool {
		return 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z' || '0' <= char && char <= '9' || strings.ContainsRune("/._-+@%,:=", char)
	}
	if strings.TrimLeftFunc(strings.ReplaceAll(path, "<host>", ""), isPlain) == "" {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// moveOne is Move for one folder, leaving out those named inside it. A move
// between hosts in ~/src keeps the notebook, which serves both. A notebook
// naming oldPath stays too, and names newPath, unless a store serves newPath:
// it then goes there. Nothing moves unless both moves can be done, but in a
// sparse store both notebooks are first added to the checkout.
func (e Env) moveOne(oldPath, newPath string) ([]string, error) {
	moveFolder := exists(oldPath)
	switch {
	case moveFolder && exists(newPath):
		return nil, fmt.Errorf("%s already exists", newPath)
	case !moveFolder && !exists(newPath):
		return nil, fmt.Errorf("neither %s nor %s exists", oldPath, newPath)
	}

	naming := e.readNaming()
	if named, err := e.namedFolder(e.place(oldPath)); err == nil && named == "" && e.inLayout(oldPath) && e.place(oldPath) == e.place(newPath) {
		// From one host to another in ~/src: the notebook stays where it is.
		if !moveFolder {
			return nil, fmt.Errorf("%s and %s share one notebook: %w", oldPath, newPath, errNothingToMove)
		}
		if err := move(oldPath, newPath); err != nil {
			return nil, err
		}
		return []string{fmt.Sprintf("moved %s to %s; its notebook stays", oldPath, newPath)}, nil
	}
	oldNotebook, err := e.storeNotebook(oldPath, naming)
	if err != nil {
		return nil, err
	}
	// A tracked notebook absent from disk lies outside a sparse checkout.
	if oldNotebook != "" && !exists(oldNotebook) && isTracked(oldNotebook) {
		if err := e.checkOut(oldNotebook); err != nil {
			return nil, err
		}
	}
	moveNotebook := e.serves(oldNotebook, oldPath)
	if moveFolder && moveNotebook && isWithin(oldNotebook, oldPath) {
		return nil, fmt.Errorf("%s holds its own notebook %s: move it by hand, then run folio mv again", oldPath, oldNotebook)
	}
	var newNotebook, named, marker string // named: the folder the notebook's marker names, if any
	if moveNotebook {
		if named, err = e.namedFolder(oldNotebook); err != nil {
			return nil, err
		}
		if newNotebook, err = e.storeNotebook(newPath, naming); err != nil {
			return nil, err
		}
		switch {
		case newNotebook == "" && named == "":
			return nil, fmt.Errorf("%s for the notebook %s", e.missingStore(newPath), oldNotebook)
		case newNotebook == "": // it stays, and names newPath
			newNotebook = oldNotebook
			if marker, err = e.formatMarker(newPath); err != nil {
				return nil, err
			}
		case named != "": // it takes its place in the store, and names nothing
			if err := e.layoutClash(newNotebook, oldPath, newPath); err != nil {
				return nil, err
			}
		}
	}
	changesPlace := newNotebook != oldNotebook && moveNotebook
	if changesPlace {
		// Checked out first: in a sparse store, a tracked notebook can be
		// absent from disk.
		if err := e.checkOut(newNotebook); err != nil {
			return nil, err
		}
		if exists(newNotebook) {
			return nil, fmt.Errorf("%s already exists", newNotebook)
		}
	}
	if !moveFolder && !moveNotebook {
		return nil, fmt.Errorf("%s has %w", oldPath, errNothingToMove)
	}

	var done []string
	if moveFolder {
		if err := move(oldPath, newPath); err != nil {
			return done, err
		}
		done = append(done, fmt.Sprintf("moved %s to %s", oldPath, newPath))
	}
	if changesPlace {
		if err := move(oldNotebook, newNotebook); err != nil {
			return done, err
		}
		done = append(done, fmt.Sprintf("moved %s to %s", oldNotebook, newNotebook))
	}
	if named != "" {
		if err := writeMarker(newNotebook, marker); err != nil {
			return done, err
		}
		if marker != "" {
			done = append(done, fmt.Sprintf("%s now names %s", newNotebook, newPath))
		}
	}
	return done, nil
}

// move moves src to dst: with git mv when src is tracked by the repository
// holding both, so git records a rename; else by renaming, or by copying then
// deleting when the rename crosses file systems.
func move(src, dst string) error {
	if !isDir(filepath.Dir(dst)) {
		return fmt.Errorf("%s does not exist", filepath.Dir(dst))
	}
	if isTracked(src) && sameRepo(src, dst) {
		_, err := gitcmd.Run(filepath.Dir(src), "mv", "--", filepath.Base(src), dst)
		return err
	}
	err := os.Rename(src, dst)
	if errors.Is(err, syscall.EXDEV) {
		if err := copyTree(src, dst); err != nil {
			return err
		}
		return os.RemoveAll(src)
	}
	return err
}

// isTracked reports whether git tracks path or anything under it.
func isTracked(path string) bool {
	_, err := gitcmd.Run(filepath.Dir(path), "ls-files", "--error-unmatch", "--", filepath.Base(path))
	return err == nil
}

// sameRepo reports whether src and dst's parent lie in one repository's work
// tree.
func sameRepo(src, dst string) bool {
	srcTop, err := gitcmd.Run(filepath.Dir(src), "rev-parse", "--show-toplevel")
	if err != nil {
		return false
	}
	dstTop, err := gitcmd.Run(filepath.Dir(dst), "rev-parse", "--show-toplevel")
	return err == nil && srcTop == dstTop
}
