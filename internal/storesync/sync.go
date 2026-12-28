// Package storesync keeps folio's stores in step with their remotes: it
// commits local changes, merges remote ones without touching files being
// edited, keeps both sides of a conflict, scans for secrets and pushes.
package storesync

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nodataxyz/folio/internal/gitcmd"
	"github.com/nodataxyz/folio/internal/notebook"
)

// lockWait is how long a sync waits for another one holding the same store
// (a variable so tests can shorten it).
var lockWait = 30 * time.Second

// upstream names the branch a store's branch tracks.
const upstream = "@{upstream}"

// Syncer syncs stores. Its zero value is not usable: build it with New.
type Syncer struct {
	Host       string           // names this machine in commits and conflict files
	Gitleaks   string           // path to gitleaks; "" blocks every push
	StatusFile string           // where each store's last sync is recorded
	Now        func() time.Time // the clock
	Notebooks  notebook.Env     // where notebooks' folders are looked for
}

// New returns a Syncer for this machine.
func New() (Syncer, error) {
	host, err := os.Hostname()
	if err != nil {
		return Syncer{}, err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return Syncer{}, err
	}
	notebooks, err := notebook.NewEnv()
	if err != nil {
		return Syncer{}, err
	}
	gitleaks, _ := exec.LookPath("gitleaks")
	return Syncer{
		Notebooks:  notebooks,
		Host:       host,
		Gitleaks:   gitleaks,
		StatusFile: filepath.Join(cache, "folio", "status.json"),
		Now:        time.Now,
	}, nil
}

// Outcome tells what one store's sync did.
type Outcome struct {
	Skipped   string   // why the store was not synced, if it was not
	Committed bool     // local changes were committed
	Merged    bool     // remote changes were merged in
	Conflicts []string // conflict files written beside notes
	Retry     bool     // a file changed during the merge: the next sync retries
	Pushed    bool     // commits were pushed
}

// Changed reports whether the sync changed anything, or must retry.
func (o Outcome) Changed() bool {
	return o.Committed || o.Merged || o.Retry || o.Pushed
}

// String summarises the outcome in one line.
func (o Outcome) String() string {
	if o.Skipped != "" {
		return "skipped: " + o.Skipped
	}
	if !o.Changed() {
		return "up to date"
	}
	var parts []string
	if o.Committed {
		parts = append(parts, "committed")
	}
	if o.Merged {
		parts = append(parts, "merged")
	}
	if len(o.Conflicts) > 0 {
		parts = append(parts, "conflicts kept in "+strings.Join(o.Conflicts, ", "))
	}
	if o.Retry {
		parts = append(parts, "a file changed during the merge, retrying later")
	}
	if o.Pushed {
		parts = append(parts, "pushed")
	}
	return strings.Join(parts, ", ")
}

// Store syncs one store and records the result in the status file.
func (s Syncer) Store(store string) (Outcome, error) {
	outcome, err := s.cycle(store)
	if outcome.Skipped == "" && !outcome.Retry {
		if recordErr := s.record(store, err); recordErr != nil && err == nil {
			err = recordErr
		}
	}
	return outcome, err
}

// state is what decides how a store syncs.
type state struct {
	gitDir      string // the store's git folder
	skip        string // why the store cannot sync, if it cannot
	hasUpstream bool   // the branch tracks a remote branch that exists
}

// probe works out store's state: the one place that decides whether a store
// can sync.
func probe(store string) state {
	gitDir, err := gitcmd.Run(store, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return state{skip: "not a git repository"}
	}
	if remotes, _ := gitcmd.Run(store, "remote"); remotes == "" {
		return state{gitDir: gitDir, skip: "no remote"}
	}
	_, err = gitcmd.Run(store, "rev-parse", "--verify", "-q", upstream)
	return state{gitDir: gitDir, hasUpstream: err == nil}
}

// unpushed names the commits not yet on the remote.
func (st state) unpushed() string {
	if st.hasUpstream {
		return upstream + "..HEAD"
	}
	return "HEAD" // never pushed: all of them
}

// cycle runs one sync of store, under its lock: commit, fetch, merge, grow the
// checkout, scan, push. The growth may fetch files, so it comes once the
// commit is made and the remote was reached.
func (s Syncer) cycle(store string) (Outcome, error) {
	var outcome Outcome
	st := probe(store)
	if st.skip != "" {
		outcome.Skipped = st.skip
		return outcome, nil
	}
	unlock, err := lock(filepath.Join(st.gitDir, "folio-sync.lock"), lockWait)
	if err != nil {
		outcome.Skipped = "another sync holds it"
		return outcome, nil
	}
	defer unlock()
	for _, marker := range []string{"MERGE_HEAD", "rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(st.gitDir, marker)); err == nil {
			return outcome, fmt.Errorf("a merge or rebase is in progress in %s: finish it first", store)
		}
	}

	if err := keepCheckedOut(store); err != nil {
		return outcome, err
	}
	if outcome.Committed, err = s.commit(store); err != nil {
		return outcome, err
	}
	if _, err := gitcmd.Run(store, "fetch", "-q"); err != nil {
		return outcome, err
	}
	if st.hasUpstream {
		merge, err := s.integrate(store, st.gitDir)
		outcome.Merged, outcome.Conflicts, outcome.Retry = merge.merged, merge.conflicts, merge.retry
		if err != nil || merge.retry {
			return outcome, err
		}
	}
	if err := s.growCheckout(store); err != nil {
		return outcome, err
	}

	if !st.hasUpstream && !hasCommit(store) {
		return outcome, nil // an empty store: nothing to push yet
	}
	if n, err := countCommits(store, st.unpushed()); err != nil || n == 0 {
		return outcome, err
	}
	if err := s.scan(store, st.unpushed()); err != nil {
		return outcome, err
	}
	push := []string{"push", "-q"}
	if !st.hasUpstream {
		push = append(push, "-u", "origin", "HEAD")
	}
	if _, err := gitcmd.Run(store, push...); err != nil {
		return outcome, err
	}
	outcome.Pushed = true
	return outcome, nil
}

// changes returns store's git status --porcelain, without taking git's
// optional index lock (a poll must not collide with the user's git).
func changes(store string) (string, error) {
	return gitcmd.Run(store, "--no-optional-locks", "status", "--porcelain")
}

// commit commits every change in store; it reports whether there was any.
func (s Syncer) commit(store string) (bool, error) {
	status, err := changes(store)
	if err != nil || status == "" {
		return false, err
	}
	if _, err := gitcmd.Run(store, "add", "--all"); err != nil {
		return false, err
	}
	_, err = gitcmd.Run(store, "commit", "-q", "-m", s.Host+" · "+s.Now().UTC().Format(time.RFC3339))
	return err == nil, err
}

// hasCommit reports whether store has any commit.
func hasCommit(store string) bool {
	_, err := gitcmd.Run(store, "rev-parse", "--verify", "-q", "HEAD")
	return err == nil
}

// countCommits returns the number of commits in revisions.
func countCommits(store, revisions string) (int, error) {
	count, err := gitcmd.Run(store, "rev-list", "--count", revisions)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(count)
}

// scan runs gitleaks over the commits in revisions; a finding, or gitleaks
// missing, blocks the push.
func (s Syncer) scan(store, revisions string) error {
	if s.Gitleaks == "" {
		return errors.New("gitleaks not installed: not pushing")
	}
	cmd := exec.Command(s.Gitleaks, "git", "--log-opts="+revisions, "--redact", "--no-banner", "--log-level", "error", ".")
	cmd.Dir = store
	out, err := cmd.CombinedOutput()
	switch {
	case err == nil:
		return nil
	case gitcmd.ExitCode(err) == 1:
		return errors.New("gitleaks found a secret in unpushed commits: not pushing")
	default:
		return fmt.Errorf("gitleaks: %w: %s", err, strings.TrimSpace(string(out)))
	}
}

// keepCheckedOut adds to a sparse store's checkout every notebook on disk, so
// a new one can be committed.
func keepCheckedOut(store string) error {
	if !isSparse(store) {
		return nil
	}
	var names []string
	for _, dir := range notebook.Notebooks(store) {
		names = append(names, filepath.Base(dir))
	}
	return addToCheckout(store, names)
}

// growCheckout adds to a sparse store's checkout every notebook whose folder
// exists on this machine, plus the store's template. It never removes one.
func (s Syncer) growCheckout(store string) error {
	outside, err := outsideCheckout(store)
	if err != nil {
		return err
	}
	var names []string
	for name, marker := range outside {
		if name == notebook.TemplateDir || s.Notebooks.HasFolder(filepath.Join(store, name), marker) {
			names = append(names, name)
		}
	}
	return addToCheckout(store, names)
}

// outsideCheckout returns the committed folders of store that its sparse
// checkout leaves out, each with its notebook marker's content; none when store
// is not sparse.
func outsideCheckout(store string) (map[string]string, error) {
	if !isSparse(store) || !hasCommit(store) {
		return nil, nil
	}
	inCheckout, err := checkedOut(store)
	if err != nil {
		return nil, err
	}
	tracked, err := gitcmd.Run(store, "ls-tree", "-d", "--name-only", "-z", "HEAD")
	if err != nil {
		return nil, err
	}
	outside := map[string]string{}
	for _, name := range strings.Split(tracked, "\x00") {
		if name != "" && !inCheckout[name] {
			outside[name] = ""
		}
	}
	if len(outside) == 0 {
		return nil, nil
	}
	// The markers that are not empty: -z ends each path, not each line, as
	// HEAD:<notebook>/.notebook NUL <line>. The flags undo what the user's git
	// configuration may set.
	found, err := gitcmd.Run(store, "grep", "-G", "--no-color", "--no-line-number", "--no-column", "--full-name", "-a", "-z", "-e", ".",
		"HEAD", "--", ":(glob)*/"+notebook.NotebookMarker)
	if err != nil && gitcmd.ExitCode(err) != 1 { // 1: no match
		return nil, err
	}
	for _, match := range strings.Split(found, "\n") {
		path, line, _ := strings.Cut(match, "\x00")
		name := filepath.Dir(strings.TrimPrefix(path, "HEAD:"))
		if _, ok := outside[name]; ok {
			outside[name] += line + "\n"
		}
	}
	return outside, nil
}

// checkedOut returns the folders in store's sparse checkout.
func checkedOut(store string) (map[string]bool, error) {
	listed, err := gitcmd.Run(store, "sparse-checkout", "list")
	if err != nil {
		return nil, err
	}
	folders := map[string]bool{}
	for _, name := range strings.Split(listed, "\n") {
		folders[name] = true
	}
	return folders, nil
}

// addToCheckout adds the folders names to store's sparse checkout, unless they
// are all in it.
func addToCheckout(store string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	inCheckout, err := checkedOut(store)
	if err != nil {
		return err
	}
	names = slices.DeleteFunc(names, func(name string) bool { return inCheckout[name] })
	if len(names) == 0 {
		return nil
	}
	_, err = gitcmd.Run(store, append([]string{"sparse-checkout", "add", "--"}, names...)...)
	return err
}

// CheckOut adds a store notebook to its store's sparse checkout, so git can
// read and write it there; a store that is not sparse is left alone. It
// implements notebook.Env.CheckOut.
func CheckOut(notebookDir string) error {
	store := filepath.Dir(notebookDir)
	if !isSparse(store) {
		return nil
	}
	_, err := gitcmd.Run(store, "sparse-checkout", "add", "--", filepath.Base(notebookDir))
	return err
}

// isSparse reports whether store is a sparse checkout.
func isSparse(store string) bool {
	sparse, _ := gitcmd.Run(store, "config", "--bool", "core.sparseCheckout")
	return sparse == "true"
}
