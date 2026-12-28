package notebook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests of the store notebooks naming the folder they serve in their marker.

// wantMarker fails the test unless notebook's marker is want.
func wantMarker(t *testing.T, notebook, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(notebook, NotebookMarker))
	if err != nil || string(got) != want {
		t.Fatalf("marker of %s: got %q, %v, want %q", notebook, got, err, want)
	}
}

func TestParseMarker(t *testing.T) {
	env := newTestEnv(t)
	for marker, want := range map[string]string{
		"":              "",
		" \n":           "",
		"~/ops":         filepath.Join(env.Home, "ops"),
		"~/ops\r\n":     filepath.Join(env.Home, "ops"),
		"~/a b/./deep/": filepath.Join(env.Home, "a b", "deep"),
	} {
		if got, err := env.parseMarker(marker); err != nil || got != want {
			t.Errorf("%q: got %q, %v, want %q", marker, got, err, want)
		}
	}
	for _, marker := range []string{"ops", "/ops", "~", "~/", "~/.", "~/../ops", "~/a/../..", "~other/ops", "~//ops", "~/a\n~/b"} {
		if got, err := env.parseMarker(marker); err == nil {
			t.Errorf("%q: got %q, want an error", marker, got)
		}
	}
}

func TestNamedNotebookInit(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	write(t, filepath.Join(storeDir, TemplateDir, "store.md"), "")
	store(t, filepath.Join(env.Home, notesRoot, "other"))
	tool := repo(t, filepath.Join(env.Home, "tool"))
	want := filepath.Join(storeDir, "tool")

	_, err := env.Init(tool, Place{}, nil)
	wantError(t, err, "no store serves "+tool+": folio init --store <owner>")
	wantError(t, err, "stores: other, owner")
	_, err = env.Init(tool, Place{Store: "nobody"}, nil)
	wantError(t, err, "no store named nobody")
	got, err := env.Init(tool, Place{}, pick(2)) // local, other, owner
	wantPath(t, got, err, want)
	wantMarker(t, want, "~/tool\n")
	if !isFile(filepath.Join(want, "store.md")) {
		t.Fatal("store template missing")
	}
	for _, place := range []Place{{}, {Store: "owner"}} { // idempotent
		got, err = env.Init(tool, place, nil)
		wantPath(t, got, err, want)
	}
	_, err = env.Init(tool, Place{Store: "other"}, nil)
	wantError(t, err, "the store "+storeDir+" serves "+tool)
	_, err = env.Init(tool, Place{Local: true}, nil)
	wantError(t, err, "has its notebook in "+want)
}

func TestNamedNotebookInitRefuses(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	taken := notebookAt(t, filepath.Join(storeDir, "taken"))
	for folder, fragment := range map[string]string{
		"taken":   "another folder",
		".hidden": "starting with a dot",
		"a\nb":    "cannot name",
	} {
		_, err := env.Init(mkdir(t, filepath.Join(env.Home, folder)), Place{Store: "owner"}, nil)
		wantError(t, err, fragment)
	}
	_, err := env.Init(mkdir(t, filepath.Join(t.TempDir(), "outside")), Place{Store: "owner"}, nil)
	wantError(t, err, "below ~")
	wantMarker(t, taken, "")
}

func TestNamedNotebookFind(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	want := namedAt(t, filepath.Join(storeDir, "any-name"), "~/tool\n")
	namedAt(t, filepath.Join(storeDir, "broken"), "nonsense\n")
	tool := repo(t, filepath.Join(env.Home, "tool"))
	worktree := filepath.Join(env.Home, "elsewhere", "feature")
	run(t, tool, "git", "worktree", "add", "-q", "-b", "feature", worktree)
	nested := repo(t, filepath.Join(tool, "vendor", "nested"))

	for _, dir := range []string{tool, mkdir(t, filepath.Join(tool, "deep")), worktree, nested} {
		got, err := env.Find(dir)
		wantPath(t, got, err, want)
	}
	plain := namedAt(t, filepath.Join(storeDir, "plain"), "~/plain\n")
	local := notebookAt(t, filepath.Join(env.Home, "plain", "topic", LocalDir))
	got, err := env.Find(filepath.Join(env.Home, "plain", "topic"))
	wantPath(t, got, err, local) // outside a repository, the nearest wins
	got, err = env.Find(mkdir(t, filepath.Join(env.Home, "plain", "other")))
	wantPath(t, got, err, plain)
	_, err = env.Find(mkdir(t, filepath.Join(env.Home, "toolbox")))
	wantError(t, err, ErrNoNotebook.Error())

	namedAt(t, filepath.Join(storeDir, "second"), "~/tool\n")
	_, err = env.Find(tool)
	wantError(t, err, "all name "+tool)
}

func TestNamedNotebookThroughASymlink(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	real := mkdir(t, filepath.Join(t.TempDir(), "real"))
	if err := os.Symlink(real, filepath.Join(env.Home, "link")); err != nil {
		t.Fatal(err)
	}
	want := namedAt(t, filepath.Join(storeDir, "link"), "~/link\n")
	got, err := env.Find(filepath.Join(env.Home, "link"))
	wantPath(t, got, err, want)
}

// A layout project never gets a notebook that names another folder, whether
// by its place in the store or by a parent's name.
func TestNamedNotebookLeavesTheLayoutAlone(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	namedAt(t, filepath.Join(storeDir, "tool"), "~/tool\n")
	namedAt(t, filepath.Join(storeDir, "code"), "~/src\n")
	mkdir(t, filepath.Join(env.Home, "tool"))
	owner := filepath.Join(env.Home, codeRoot, "GitHub", "owner")
	project := mkdir(t, filepath.Join(owner, "tool"))

	_, err := env.Find(project)
	wantError(t, err, ErrNoNotebook.Error())
	_, err = env.Init(project, Place{}, nil)
	wantError(t, err, "another folder")
	if problems := env.Check(); len(problems) != 0 {
		t.Fatalf("unexpected problems: %q", problems)
	}
	if _, err := env.Move(project, filepath.Join(owner, "renamed")); err != nil {
		t.Fatal(err)
	}
	_, err = env.Forget(project, yes)
	wantError(t, err, "has no notebook")
	wantMarker(t, filepath.Join(storeDir, "tool"), "~/tool\n")
}

func TestNamedNotebookCheck(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	for name, marker := range map[string]string{
		"fine": "~/fine\n", "gone": "~/gone\n", "broken": "fine\n",
		"one": "~/shared\n", "two": "~/shared\n", "layout": "~/src/GitHub/owner/project\n",
	} {
		namedAt(t, filepath.Join(storeDir, name), marker)
	}
	for _, folder := range []string{"fine", "shared", "src/GitHub/owner/project"} {
		mkdir(t, filepath.Join(env.Home, folder))
	}

	problems := env.Check()
	got := strings.Join(problems, "\n")
	for _, want := range []string{
		"gone: orphan, " + filepath.Join(env.Home, "gone") + " is gone",
		"broken: marker \"fine\" names no folder",
		"one and " + filepath.Join(storeDir, "two") + " all name",
		"layout: names " + filepath.Join(env.Home, "src/GitHub/owner/project") + ", whose notebook goes in " + filepath.Join(storeDir, "project"),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %q:\n%s", want, got)
		}
	}
	if len(problems) != 5 { // the shared folder once per notebook
		t.Errorf("want 5 problems, got:\n%s", got)
	}
}

func TestNamedNotebookMove(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	notebook := namedAt(t, filepath.Join(storeDir, "tool"), "~/tool\n")
	tool := mkdir(t, filepath.Join(env.Home, "tool"))
	kit := filepath.Join(env.Home, "kit")

	if _, err := env.Move(tool, kit); err != nil {
		t.Fatal(err)
	}
	wantMarker(t, notebook, "~/kit\n")
	got, err := env.Find(kit)
	wantPath(t, got, err, notebook)

	// Moved by hand, then told to folio.
	byHand := filepath.Join(env.Home, "by-hand")
	if err := os.Rename(kit, byHand); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Move(kit, byHand); err != nil {
		t.Fatal(err)
	}
	wantMarker(t, notebook, "~/by-hand\n")

	// Into the layout: the notebook takes its place there and names nothing.
	project := filepath.Join(mkdir(t, filepath.Join(env.Home, codeRoot, "GitHub", "owner")), "project")
	if _, err := env.Move(byHand, project); err != nil {
		t.Fatal(err)
	}
	wantMarker(t, filepath.Join(storeDir, "project"), "")
	got, err = env.Find(project)
	wantPath(t, got, err, filepath.Join(storeDir, "project"))
}

func TestNamedNotebookMoveRefusesATakenFolder(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	notebook := namedAt(t, filepath.Join(storeDir, "tool"), "~/tool\n")
	namedAt(t, filepath.Join(storeDir, "kit"), "~/kit\n")
	tool := mkdir(t, filepath.Join(env.Home, "tool"))

	_, err := env.Move(tool, filepath.Join(env.Home, "kit"))
	wantError(t, err, "already exists")
	wantMarker(t, notebook, "~/tool\n")
	if !isDir(tool) {
		t.Fatal("a refused move moved the folder")
	}
}

func TestNamedNotebookForget(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	notebook := namedAt(t, filepath.Join(storeDir, "any-name"), "~/tool\n")
	tool := mkdir(t, filepath.Join(env.Home, "tool"))

	_, err := env.Forget(tool, yes)
	wantError(t, err, "only an orphan")
	if err := os.Remove(tool); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Forget(tool, yes); err != nil || exists(notebook) {
		t.Fatalf("forget failed: %v", err)
	}
}

func TestNamedNotebookMoveBetweenHosts(t *testing.T) {
	env := newTestEnv(t)
	notebook := namedAt(t, filepath.Join(store(t, filepath.Join(env.Home, notesRoot, "owner")), "project"), "~/src/GitHub/owner/project\n")
	github := mkdir(t, filepath.Join(env.Home, codeRoot, "GitHub", "owner", "project"))
	forgejo := filepath.Join(mkdir(t, filepath.Join(env.Home, codeRoot, "Forgejo", "owner")), "project")

	if _, err := env.Move(github, forgejo); err != nil {
		t.Fatal(err)
	}
	wantMarker(t, notebook, "")
	got, err := env.Find(forgejo)
	wantPath(t, got, err, notebook)
}

func TestNamedNotebookMoveBetweenHostsRefusesAClash(t *testing.T) {
	env := newTestEnv(t)
	notebook := namedAt(t, filepath.Join(store(t, filepath.Join(env.Home, notesRoot, "owner")), "project"), "~/src/A/owner/project\n")
	from := mkdir(t, filepath.Join(env.Home, codeRoot, "A", "owner", "project"))
	mkdir(t, filepath.Join(env.Home, codeRoot, "B", "owner", "project"))
	to := filepath.Join(mkdir(t, filepath.Join(env.Home, codeRoot, "C", "owner")), "project")

	_, err := env.Move(from, to)
	wantError(t, err, "clash")
	wantMarker(t, notebook, "~/src/A/owner/project\n")
	if !isDir(from) {
		t.Fatal("a refused move moved the folder")
	}
}

func TestMoveListsTheFoldersNamedInside(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	inside := namedAt(t, filepath.Join(storeDir, "inside"), "~/work/deep/inside\n")
	namedAt(t, filepath.Join(storeDir, "beside"), "~/workshop\n")
	namedAt(t, filepath.Join(storeDir, "orphan"), "~/work/gone\n")
	oldInside := mkdir(t, filepath.Join(env.Home, "work", "deep", "inside"))
	newInside := filepath.Join(env.Home, "moved", "deep", "inside")

	done, err := env.Move(filepath.Join(env.Home, "work"), filepath.Join(env.Home, "moved"))
	if err != nil || len(done) != 2 || !strings.HasSuffix(done[1], "folio mv "+oldInside+" "+newInside) {
		t.Fatalf("want the move and the command for inside, got %q, %v", done, err)
	}
	wantMarker(t, inside, "~/work/deep/inside\n")
	if _, err := env.Move(oldInside, newInside); err != nil { // the command it gave
		t.Fatal(err)
	}
	wantMarker(t, inside, "~/moved/deep/inside\n")
}

func TestMoveListsTheFoldersNamedInsideBetweenHosts(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	notebookAt(t, filepath.Join(storeDir, "project"))
	namedAt(t, filepath.Join(storeDir, "sub"), "~/src/A/owner/project/sub\n")
	from := filepath.Join(env.Home, codeRoot, "A", "owner", "project")
	mkdir(t, filepath.Join(from, "sub"))
	to := filepath.Join(mkdir(t, filepath.Join(env.Home, codeRoot, "B", "owner")), "project")

	done, err := env.Move(from, to)
	if err != nil || len(done) != 2 || !strings.Contains(done[1], "folio mv "+filepath.Join(from, "sub")) {
		t.Fatalf("want the move and the command for sub, got %q, %v", done, err)
	}
}

func TestMoveRefusesAFolderHoldingItsOwnNotebook(t *testing.T) {
	env := newTestEnv(t)
	from, to := filepath.Join(env.Home, "GitHub", "from"), filepath.Join(env.Home, "GitHub", "to")
	namedAt(t, filepath.Join(store(t, from), "from"), "~/GitHub/from\n")

	_, err := env.Move(from, to)
	wantError(t, err, "move it by hand")
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Move(from, to); err != nil {
		t.Fatal(err)
	}
	wantMarker(t, filepath.Join(to, StoreDir, "from"), "~/GitHub/to\n")
}

func TestNamedNotebookBesideALocalOne(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	namedAt(t, filepath.Join(storeDir, "tool"), "~/tool\n")
	tool := mkdir(t, filepath.Join(env.Home, "tool"))
	notebookAt(t, filepath.Join(tool, LocalDir))

	for _, dir := range []string{tool, mkdir(t, filepath.Join(tool, "deep"))} {
		_, err := env.Find(dir)
		wantError(t, err, tool+" has two notebooks")
		_, err = env.Init(tool, Place{}, nil)
		wantError(t, err, tool+" has two notebooks")
	}
	if problems := env.Check(); len(problems) != 1 || !strings.Contains(problems[0], "has two notebooks") {
		t.Fatalf("got problems %q", problems)
	}
}

func TestInitKeepsAnExistingLocalNotebook(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	tool := mkdir(t, filepath.Join(env.Home, "tool"))
	local := notebookAt(t, filepath.Join(tool, LocalDir))

	got, err := env.Init(tool, Place{}, nil)
	wantPath(t, got, err, local)
	_, err = env.Init(tool, Place{Store: "owner"}, nil)
	wantError(t, err, "has its notebook in "+local)
	if exists(filepath.Join(storeDir, "tool")) {
		t.Fatal("a refused init created a notebook")
	}
}

func TestInitAfterForgetBeforeASync(t *testing.T) {
	env := newTestEnv(t)
	storeDir := syncedStore(t, filepath.Join(env.Home, notesRoot, "owner"))
	notebook := namedAt(t, filepath.Join(storeDir, "tool"), "~/tool\n")
	run(t, storeDir, "git", "add", "-A")
	run(t, storeDir, "git", "commit", "-q", "-m", "notes")
	tool := filepath.Join(env.Home, "tool")
	if _, err := env.Forget(tool, yes); err != nil {
		t.Fatal(err)
	}
	got, err := env.Init(mkdir(t, tool), Place{Store: "owner"}, nil)
	wantPath(t, got, err, notebook)
}

// A notebook naming a parent of store-served projects is never theirs, even
// from a subfolder or a nested repository, whose reference folder no store
// serves.
func TestNamedNotebookOfAParentStopsAtTheLayout(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	code := namedAt(t, filepath.Join(storeDir, "code"), "~/src\n")
	owner := filepath.Join(env.Home, codeRoot, "GitHub", "owner")
	notebookAt(t, filepath.Join(storeDir, "plain"))
	for _, dir := range []string{
		mkdir(t, filepath.Join(owner, "plain", "sub")),
		repo(t, filepath.Join(owner, "plain", "nested")),
		mkdir(t, filepath.Join(owner, "none", "sub")),
	} {
		_, err := env.Find(dir)
		wantError(t, err, ErrNoNotebook.Error())
	}
	got, err := env.Find(mkdir(t, filepath.Join(env.Home, codeRoot, "GitHub", "storeless", "project")))
	wantPath(t, got, err, code)
}

func TestMoveListsTheFoldersNamedInsideAFolderMovedByHand(t *testing.T) {
	env := newTestEnv(t)
	storeDir := store(t, filepath.Join(env.Home, notesRoot, "owner"))
	namedAt(t, filepath.Join(storeDir, "in"), "~/my work/it's in\n")
	oldPath, newPath := filepath.Join(env.Home, "my work"), filepath.Join(env.Home, "moved")
	mkdir(t, filepath.Join(newPath, "it's in"))

	done, err := env.Move(oldPath, newPath)
	if err != nil || len(done) != 1 {
		t.Fatalf("want one command, got %q, %v", done, err)
	}
	_, command, _ := strings.Cut(done[0], ": folio mv ")
	want := filepath.Join(oldPath, "it's in") + "\n" + filepath.Join(newPath, "it's in")
	if got := run(t, env.Home, "sh", "-c", `printf '%s\n' `+command); got != want {
		t.Fatalf("the shell reads %q, want %q", got, want)
	}
	if err := os.Remove(filepath.Join(newPath, "it's in")); err != nil {
		t.Fatal(err)
	}
	_, err = env.Move(oldPath, newPath)
	wantError(t, err, "no notebook to move")
}
