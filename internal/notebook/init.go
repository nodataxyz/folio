package notebook

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Confirm asks the user a yes/no question; nil means no one can answer.
type Confirm func(question string) bool

// Choose asks the user to pick one of options and returns its index, -1 for
// none; nil means no one can answer.
type Choose func(question string, options []string) int

// Place says where Init creates the notebook of a folder no store serves. The
// zero Place leaves it to the user.
type Place struct {
	Local bool   // a local notes/ in the folder, unless its store notebook exists
	Store string // the store of this name (see StoreNames), naming the folder
}

// Init creates the notebook of folder dir and returns it; an existing one is
// returned as is. With a store serving the reference folder, the notebook
// goes there. Otherwise it goes where place says, else where choose's answer
// says: a store, in a notebook naming the folder, or a local notes/ in it.
func (e Env) Init(dir string, place Place, choose Choose) (string, error) {
	here, err := e.locate(dir)
	switch {
	case err != nil:
		return "", err
	case here.store != "":
		return "", fmt.Errorf("inside the store %s, not a project folder", here.store)
	case here.ref == e.Home:
		return "", errors.New("~ itself has no notebook")
	}
	if here.notebook == "" && !place.Local {
		if local := filepath.Join(here.ref, LocalDir); IsNotebook(local) {
			if place.Store != "" {
				return "", fmt.Errorf("%s has its notebook in %s", here.ref, local)
			}
			return local, nil
		}
	}
	stores, _ := e.Stores()
	names := StoreNames(stores)
	if here.notebook == "" && place == (Place{}) {
		if place, err = e.askPlace(here, stores, names, choose); err != nil {
			return "", err
		}
	}
	if place.Local {
		if e.serves(here.notebook, here.ref) {
			return "", fmt.Errorf("%s has its notebook in %s", here.ref, here.notebook)
		}
		return e.createLocal(here.ref)
	}
	var store string // the one place names, if any
	if place.Store != "" {
		i := slices.Index(names, place.Store)
		if i < 0 {
			return "", fmt.Errorf("no store named %s: %s", place.Store, listStores(names))
		}
		store = stores[i]
	}
	if here.notebook != "" {
		if store != "" && store != filepath.Dir(here.notebook) {
			return "", fmt.Errorf("the store %s serves %s", filepath.Dir(here.notebook), here.ref)
		}
		if err := e.localClash(here.notebook, here.ref); err != nil {
			return "", err
		}
		return e.createInStore(here.notebook, here.ref, "")
	}
	marker, err := e.formatMarker(here.ref)
	if err != nil {
		return "", err
	}
	name := filepath.Base(here.ref)
	if strings.HasPrefix(name, ".") {
		return "", fmt.Errorf("a store skips folders starting with a dot: no notebook %s", name)
	}
	return e.createInStore(filepath.Join(store, name), here.ref, marker)
}

// askPlace asks where to create the notebook of a folder no store serves: a
// local notes/ or one of stores, called names.
func (e Env) askPlace(here location, stores, names []string, choose Choose) (Place, error) {
	missing := e.missingStore(here.ref)
	if choose == nil {
		return Place{}, fmt.Errorf("%s: folio init --store <owner> creates its notebook in an owner's store (%s), folio init --local a local %s/ here",
			missing, listStores(names), LocalDir)
	}
	local := fmt.Sprintf("a local %s/ here", LocalDir)
	if here.inRepo {
		local += ", inside the repository"
	}
	options := []string{local}
	for i, name := range names {
		options = append(options, fmt.Sprintf("%s's store, %s", name, stores[i]))
	}
	switch answer := choose(missing+": create its notebook in", options); answer {
	case -1:
		return Place{}, errors.New("no notebook created")
	case 0:
		return Place{Local: true}, nil
	default:
		return Place{Store: names[answer-1]}, nil
	}
}

// listStores names the stores, for messages.
func listStores(names []string) string {
	if len(names) == 0 {
		return "there is no store"
	}
	return "stores: " + strings.Join(names, ", ")
}

// createLocal creates folder ref's local notebook.
func (e Env) createLocal(ref string) (string, error) {
	notebook := filepath.Join(ref, LocalDir)
	if IsNotebook(notebook) {
		return notebook, nil
	}
	return create(notebook, e.template(""), "")
}

// createInStore creates folder ref's store notebook with marker as its marker.
// It refuses a place another folder's notebook holds.
func (e Env) createInStore(notebook, ref, marker string) (string, error) {
	// Checked out first: in a sparse store, a tracked notebook can be absent
	// from disk.
	if err := e.checkOut(notebook); err != nil {
		return "", err
	}
	if IsNotebook(notebook) {
		named, err := e.namedFolder(notebook)
		if err != nil {
			return "", err
		}
		// An empty marker serves only the folder the layout gives.
		if named == ref || (named == "" && marker == "") {
			return notebook, nil
		}
		if marker == "" {
			return "", fmt.Errorf("%s is the notebook of another folder", notebook)
		}
		return "", fmt.Errorf("%s is the notebook of another folder: use another store, or create %s with the line %s", notebook,
			filepath.Join(filepath.Dir(notebook), "<other name>", NotebookMarker), strings.TrimSpace(marker))
	}
	return create(notebook, e.template(filepath.Dir(notebook)), marker)
}

// template returns the template for a new notebook in store (empty for a
// local notebook): the store's own, else the global one, else "" for none.
func (e Env) template(store string) string {
	if store != "" && isDir(filepath.Join(store, TemplateDir)) {
		return filepath.Join(store, TemplateDir)
	}
	if isDir(e.Template) {
		return e.Template
	}
	return ""
}

// create makes notebook from template, with marker as its marker, and returns it. It is built in a hidden
// staging folder, then moved into place, so a failure never leaves half a
// notebook behind.
func create(notebook, template, marker string) (string, error) {
	if exists(notebook) {
		return "", fmt.Errorf("%s exists and is not a notebook", notebook)
	}
	staging, err := os.MkdirTemp(filepath.Dir(notebook), ".folio-init-")
	if err != nil {
		return "", err
	}
	if err := fill(staging, template, marker); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot create %s: %w", notebook, err)
	}
	if err := os.Rename(staging, notebook); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	return notebook, nil
}

// fill copies template (if any) into the empty folder dir and adds the
// notebook marker, with marker as its content.
func fill(dir, template, marker string) error {
	if template != "" {
		if err := copyTree(template, dir); err != nil {
			return err
		}
	}
	return writeMarker(dir, marker)
}

// copyTree copies folder src into dst, which may exist, never overwriting a
// file and keeping permissions. Symlinks are copied as symlinks.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return ignoreExisting(os.Symlink(link, target))
		default:
			return ignoreExisting(copyFile(path, target, info.Mode().Perm()))
		}
	})
}

// copyFile streams file src to dst, created with perm; fails with
// fs.ErrExist when dst exists.
func copyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// ignoreExisting turns an error for an already existing target into success.
func ignoreExisting(err error) error {
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}
