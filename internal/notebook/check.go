package notebook

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Check reports the problems of every store's notebooks: orphan, clashing,
// nested and stray notebooks; also misplaced store markers. The storesync package checks
// how stores sync. It changes nothing.
func (e Env) Check() []string {
	stores, misplaced := e.Stores()
	var problems []string
	for _, marker := range misplaced {
		problems = append(problems, fmt.Sprintf("%s: store marker outside a %s/ folder", marker, StoreDir))
	}
	named := e.readNaming()
	for _, store := range stores {
		problems = append(problems, e.checkNotebooks(store, named)...)
	}
	return problems
}

// checkNotebooks reports the problems of store's visible folders.
func (e Env) checkNotebooks(store string, naming naming) []string {
	if _, err := os.ReadDir(store); err != nil {
		return []string{fmt.Sprintf("%s: %v", store, err)}
	}
	var problems []string
	for _, dir := range visibleDirs(store) {
		if !IsNotebook(dir) {
			problems = append(problems, fmt.Sprintf("%s: stray folder, not a notebook", dir))
			continue
		}
		if problem := e.checkFolder(dir, naming); problem != "" {
			problems = append(problems, fmt.Sprintf("%s: %s", dir, problem))
		}
		problems = append(problems, checkInside(dir)...)
	}
	return problems
}

// checkFolder returns the problem with the folder a store notebook serves, ""
// for none: an orphan, a clash, or a marker naming no folder or one it cannot
// serve.
func (e Env) checkFolder(notebook string, naming naming) string {
	named, err := e.namedFolder(notebook)
	if err != nil {
		return err.Error()
	}
	folder := named
	if named == "" {
		folder = e.servedFolder(notebook, "<host>")
	} else if owner, err := e.storeNotebook(named, naming); err != nil {
		return err.Error()
	} else if owner != notebook {
		return fmt.Sprintf("names %s, whose notebook goes in %s", named, owner)
	} else if err := e.localClash(notebook, named); err != nil {
		return err.Error()
	}
	switch served := e.folders(notebook, named); {
	case len(served) == 0:
		return fmt.Sprintf("orphan, %s is gone: folio mv %s <new folder>, or folio forget %s", folder, quote(folder), quote(folder))
	case len(served) > 1:
		return fmt.Sprintf("clash, one notebook serves %s: rename all but one", strings.Join(served, " and "))
	}
	return ""
}

// checkInside reports notebooks nested in notebook.
func checkInside(notebook string) []string {
	var problems []string
	_ = filepath.WalkDir(notebook, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s: %v", path, err))
		case entry.IsDir() && path != notebook && IsNotebook(path):
			problems = append(problems, fmt.Sprintf("%s: notebook inside the notebook %s", path, notebook))
		}
		return nil
	})
	return problems
}
