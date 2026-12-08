package haconfig

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"
)

// ReloadPackages stands, in Owned, for the reloads the configuration that
// changed in the packages needs, which packageReloads finds.
const ReloadPackages = "packages"

// Owned are the directories the repository owns, by the reload a change to
// each needs.
var Owned = map[string]string{
	"automations": ReloadAutomation,
	"scripts":     ReloadScript,
	"scenes":      ReloadScene,
	"packages":    ReloadPackages,
	"dashboards":  ReloadNone,
	"themes":      ReloadThemes,
}

// UIFiles are the files Home Assistant's UI editors write, by the reload a
// change to each needs. Home Assistant's edits go to the repository, and the
// repository's come back, unless Home Assistant has edits of its own the
// repository doesn't have yet.
var UIFiles = map[string]string{
	"automations.yaml": ReloadAutomation,
	"scripts.yaml":     ReloadScript,
	"scenes.yaml":      ReloadScene,
}

// StateDir is the directory, under the configuration directory, holding
// what ha-config-sync keeps: the integration's socket, its state, and the
// directories of a deploy.
const StateDir = ".config_sync"

// Limits on a commit's files, which are YAML.
const (
	maxFile  = 1 << 20
	maxFiles = 64 << 20
)

// Deployer deploys the commits of a branch whose Checks passed to Home
// Assistant's configuration directory.
type Deployer struct {
	// Dir is Home Assistant's configuration directory.
	Dir    string
	Branch string
	GitHub *GitHub
	Hass   *Hass
	// Interval is how often it looks for a new commit.
	Interval time.Duration
	// ChecksTimeout is how long it waits for a commit's Checks before
	// skipping it.
	ChecksTimeout time.Duration

	// head is the branch's commit it last saw.
	head  string
	state deployState
	// pending is the commit waiting for its Checks, and since when.
	pending      string
	pendingSince time.Time
}

// deployState is what Deployer remembers across restarts.
type deployState struct {
	// Applied is the last commit deployed.
	Applied string `json:"applied"`
	// Skipped is the last commit refused, by its Checks or Home Assistant's,
	// which it won't try again.
	Skipped string `json:"skipped"`
}

// Run deploys until ctx is done.
func (d *Deployer) Run(ctx context.Context) error {
	if err := d.load(); err != nil {
		return err
	}
	ticker := time.NewTicker(d.Interval)
	defer ticker.Stop()
	for {
		if err := d.Poll(ctx); err != nil {
			clog.WarnContext(ctx, "deploying", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Poll looks for a new commit on the branch, and deploys it once its Checks
// passed.
func (d *Deployer) Poll(ctx context.Context) error {
	sha, changed, err := d.GitHub.Head(ctx, d.Branch, d.head)
	if err != nil {
		return err
	}
	if changed {
		d.head = sha
		if sha != d.pending {
			d.pending, d.pendingSince = sha, time.Now()
		}
	}
	if d.pending == "" || d.pending == d.state.Applied || d.pending == d.state.Skipped {
		return nil
	}
	sha = d.pending

	checks, err := d.GitHub.Checks(ctx, sha)
	if err != nil {
		return err
	}
	switch checks {
	case ChecksPending:
		// A squash merge of an up-to-date pull request holds the files its
		// Checks already passed on: no need to wait for the commit's own.
		pull, number, err := d.GitHub.PullChecks(ctx, sha)
		if err != nil {
			clog.WarnContext(ctx, "looking for the pull request's Checks", "sha", sha, "error", err)
		}
		if pull == ChecksPassed {
			clog.InfoContext(ctx, "deploying on its pull request's Checks", "sha", sha, "pull", number)
			return d.Apply(ctx, sha)
		}
		if time.Since(d.pendingSince) < d.ChecksTimeout {
			return nil
		}
		return d.skip(ctx, sha, "skipped", fmt.Sprintf("No Checks passed on %s within %s.", sha, d.ChecksTimeout))
	case ChecksFailed:
		return d.skip(ctx, sha, "skipped", fmt.Sprintf("Checks failed on %s.", sha))
	}
	return d.Apply(ctx, sha)
}

// Apply deploys sha: it replaces the owned directories that changed, and the
// UI files only the repository changed, has Home Assistant check the
// configuration, and reloads what changed, or puts them back when the check
// fails. When Home Assistant has edits of its own to a UI file the commit
// changes, it skips the commit.
func (d *Deployer) Apply(ctx context.Context, sha string) error {
	// Before touching anything: a check it can't ask for would leave the
	// files unchecked.
	version, err := d.Hass.Version(ctx)
	if err != nil {
		return fmt.Errorf("home assistant isn't serving config_sync yet: %w", err)
	}
	staging := filepath.Join(d.Dir, StateDir, "staging")
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	if err := d.extract(ctx, sha, staging); err != nil {
		return err
	}

	var changed []string
	for _, name := range slices.Sorted(maps.Keys(Owned)) {
		same, err := sameTree(filepath.Join(d.Dir, name), filepath.Join(staging, name))
		if err != nil {
			return err
		}
		if !same {
			changed = append(changed, name)
		}
	}
	ui, conflicts, err := d.uiChanges(ctx, staging)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return d.skip(ctx, sha, "failure", fmt.Sprintf("Both Home Assistant's UI and %s edited %s since %s. Kept the UI's edits, which its next sync commits over the repository's: redo those once it merges.", sha, strings.Join(conflicts, ", "), d.state.Applied))
	}
	changed = append(changed, ui...)
	if len(changed) == 0 {
		clog.InfoContext(ctx, "nothing to deploy", "sha", sha)
		return d.applied(ctx, sha, fmt.Sprintf("Nothing Home Assistant loads changed in %s.", sha))
	}

	// Before the swap, while the deployed packages are still in place.
	var packages []string
	if slices.Contains(changed, "packages") {
		packages, err = packageReloads(filepath.Join(d.Dir, "packages"), filepath.Join(staging, "packages"))
		if err != nil {
			return err
		}
	}

	previous := filepath.Join(d.Dir, StateDir, "previous")
	if moved, err := swap(d.Dir, staging, previous, changed); err != nil {
		return errors.Join(err, restore(d.Dir, previous, moved))
	}
	errs, err := d.Hass.Check(ctx)
	if err != nil {
		return errors.Join(fmt.Errorf("checking %s: %w", sha, err), restore(d.Dir, previous, changed))
	}
	if errs != "" {
		if err := restore(d.Dir, previous, changed); err != nil {
			return err
		}
		return d.skip(ctx, sha, "failure", fmt.Sprintf("Home Assistant %s refused %s, which was rolled back:\n\n%s", version, sha, errs))
	}

	reloads := reloadsOf(changed, packages)
	clog.InfoContext(ctx, "deployed", "sha", sha, "changed", changed, "reloads", reloads)
	if len(reloads) == 0 {
		return d.applied(ctx, sha, fmt.Sprintf("Deployed %s to Home Assistant %s: changed %s, which needs no reload.", sha, version, strings.Join(changed, ", ")))
	}
	unreloadable, err := d.Hass.Reload(ctx, reloads)
	if err != nil {
		// The files are valid and stay: the next reload or restart picks
		// them up.
		message := fmt.Sprintf("Deployed %s, but reloading failed: %v", sha, err)
		if err := d.Hass.Failed(ctx, KindDeploy, sha, message); err != nil {
			clog.WarnContext(ctx, "notifying", "error", err)
		}
		d.report(ctx, sha, "failure", "Reloading failed", message)
		d.state.Applied = sha
		return errors.Join(err, d.save())
	}
	summary := fmt.Sprintf("Deployed %s to Home Assistant %s: changed %s, and reloaded %s.", sha, version, strings.Join(changed, ", "), strings.Join(reloads, ", "))
	if len(unreloadable) > 0 {
		clog.WarnContext(ctx, "deployed configuration that only a restart loads", "sha", sha, "domains", unreloadable)
		summary += fmt.Sprintf(" %s can't reload: Home Assistant loads its configuration at its next restart.", strings.Join(unreloadable, ", "))
	}
	return d.applied(ctx, sha, summary)
}

// applied records sha as deployed, and reports it with summary.
func (d *Deployer) applied(ctx context.Context, sha, summary string) error {
	if err := d.Hass.Succeeded(ctx, KindDeploy, sha); err != nil {
		clog.WarnContext(ctx, "notifying", "error", err)
	}
	d.report(ctx, sha, "success", "Deployed", summary)
	d.state.Applied = sha
	return d.save()
}

// skip records sha as skipped, and reports it with conclusion, skipped or
// failure, and message.
func (d *Deployer) skip(ctx context.Context, sha, conclusion, message string) error {
	clog.WarnContext(ctx, "skipping", "sha", sha, "reason", message)
	if err := d.Hass.Failed(ctx, KindDeploy, sha, message); err != nil {
		clog.WarnContext(ctx, "notifying", "error", err)
	}
	d.report(ctx, sha, conclusion, "Not deployed", message)
	d.state.Skipped = sha
	return d.save()
}

// report adds the deploy's check run to sha. A deploy doesn't fail on it:
// Home Assistant's notification already told.
func (d *Deployer) report(ctx context.Context, sha, conclusion, title, summary string) {
	if err := d.GitHub.Report(ctx, sha, conclusion, title, summary); err != nil {
		clog.WarnContext(ctx, "reporting the deploy's check run", "sha", sha, "error", err)
	}
}

// reloadsOf returns the reloads the changed directories and UI files need,
// each once: packages' for the packages, none for dashboards, and only
// ReloadAll when packages' holds it.
func reloadsOf(changed, packages []string) []string {
	var reloads []string
	add := func(reload string) {
		if reload != ReloadNone && !slices.Contains(reloads, reload) {
			reloads = append(reloads, reload)
		}
	}
	for _, name := range changed {
		reload, ok := Owned[name]
		if !ok {
			reload = UIFiles[name]
		}
		if reload != ReloadPackages {
			add(reload)
			continue
		}
		if slices.Contains(packages, ReloadAll) {
			return []string{ReloadAll}
		}
		for _, reload := range packages {
			add(reload)
		}
	}
	return reloads
}

// uiChanges returns the UI files of staging the deploy writes: those whose
// copy on disk is still the last applied commit's, so that only the
// repository changed them. A UI file the repository and Home Assistant both
// changed is a conflict. Before any commit was applied, or for a UI file the
// commit lacks, it leaves Home Assistant's copy alone.
func (d *Deployer) uiChanges(ctx context.Context, staging string) (changed, conflicts []string, err error) {
	if d.state.Applied == "" {
		return nil, nil, nil
	}
	_, base, err := d.GitHub.Root(ctx, d.state.Applied)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(UIFiles)) {
		want, err := os.ReadFile(filepath.Join(staging, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		have, err := os.ReadFile(filepath.Join(d.Dir, name))
		missing := errors.Is(err, fs.ErrNotExist)
		if err != nil && !missing {
			return nil, nil, err
		}
		switch {
		case !missing && bytes.Equal(have, want):
			// Already Home Assistant's, as after its sync merged.
		case missing && base[name] == "", !missing && blobSHA(have) == base[name]:
			changed = append(changed, name)
		default:
			conflicts = append(conflicts, name)
		}
	}
	return changed, conflicts, nil
}

// extract writes the owned directories of sha's tarball into dir, each
// directory present even when the commit has none.
func (d *Deployer) extract(ctx context.Context, sha, dir string) error {
	for name := range Owned {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			return err
		}
	}
	body, err := d.GitHub.Tarball(ctx, sha)
	if err != nil {
		return err
	}
	defer body.Close()
	return extractOwned(body, dir)
}

// extractOwned writes the regular files of a gzipped tarball, under its top
// directory, that are UI files or in an owned directory, into dir.
func extractOwned(r io.Reader, dir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		// Symbolic links and the rest have no place in the configuration.
		if h.Typeflag != tar.TypeReg {
			continue
		}
		// Under the top directory, like owner-repo-0123abc/automations/x.yaml.
		_, name, ok := strings.Cut(h.Name, "/")
		if !ok || !filepath.IsLocal(name) {
			continue
		}
		top, _, _ := strings.Cut(name, "/")
		_, owned := Owned[top]
		if !isUIFile(name) && (!owned || top == name) {
			continue
		}
		if h.Size > maxFile {
			return fmt.Errorf("%s: %d bytes, more than %d", name, h.Size, maxFile)
		}
		if total += h.Size; total > maxFiles {
			return fmt.Errorf("the deployed files hold more than %d bytes", maxFiles)
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxFile))
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return err
		}
	}
}

// sameTree reports whether directories a and b hold the same files, a
// missing directory holding none.
func sameTree(a, b string) (bool, error) {
	fa, err := readTree(a)
	if err != nil {
		return false, err
	}
	fb, err := readTree(b)
	if err != nil {
		return false, err
	}
	return maps.EqualFunc(fa, fb, bytes.Equal), nil
}

func readTree(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path == dir {
			return fs.SkipAll
		}
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[rel] = data
		return nil
	})
	return files, err
}

// swap moves each of names from dir into previous, and from staging into
// dir, with renames on the same filesystem. It returns the names it moved
// out of dir, which restore puts back, even when it fails.
func swap(dir, staging, previous string, names []string) (moved []string, err error) {
	if err := os.RemoveAll(previous); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(previous, 0o755); err != nil {
		return nil, err
	}
	for _, name := range names {
		err := os.Rename(filepath.Join(dir, name), filepath.Join(previous, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return moved, err
		}
		moved = append(moved, name)
		if err := os.Rename(filepath.Join(staging, name), filepath.Join(dir, name)); err != nil {
			return moved, err
		}
	}
	return moved, nil
}

// restore puts each of names back from previous into dir, as swap found
// them: a name previous lacks wasn't in dir.
func restore(dir, previous string, names []string) error {
	var errs []error
	for _, name := range names {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			errs = append(errs, err)
			continue
		}
		err := os.Rename(filepath.Join(previous, name), filepath.Join(dir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (d *Deployer) statePath() string {
	return filepath.Join(d.Dir, StateDir, "state.json")
}

func (d *Deployer) load() error {
	b, err := os.ReadFile(d.statePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &d.state)
}

func (d *Deployer) save() error {
	b, err := json.Marshal(d.state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(d.statePath()), 0o700); err != nil {
		return err
	}
	tmp := d.statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, d.statePath())
}
