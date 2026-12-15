package wiring

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"walkie/internal/releases"
	"walkie/internal/statedir"
)

// Installing a harness integration writes only files walkie owns, records what it wrote, and
// leaves every other setting, hook and skill alone. A file walkie did not write is a question
// about who owns it, never something to overwrite.

// IntegrationManifest is the record of what walkie installed, so a repeat install is a no-op
// and a removal deletes only walkie's own files.
type IntegrationManifest struct {
	Version int                         `json:"v"`
	Files   map[string]IntegrationEntry `json:"files"` // absolute path -> what was written
}

// IntegrationEntry is one installed file.
type IntegrationEntry struct {
	// Harnesses that own this file. The shared skill folder is owned by more than one.
	Harnesses []string `json:"harnesses"`
	Digest    string   `json:"digest"`
}

// IntegrationFile is one file one harness gets.
type IntegrationFile struct {
	Rel     string
	Content string
	// Missing is set when the content is a built-in stand-in because the version folder
	// has no such file. An install writes the stand-in; a refresh must not.
	Missing bool
	// Home is set when the file lives under the user's home, not under the harness folder.
	// Codex shares its skill with omp and pi; omp keeps its extension under ~/.omp and pi under ~/.pi.
	Home bool
}

// assetFile is a file whose content is an asset of the installed version, with the
// stand-in as its content when the version has no such asset.
func assetFile(home, rel, assetRel, fallback string) IntegrationFile {
	data, ok := VersionAsset(home, assetRel)
	if !ok {
		data = fallback
	}
	return IntegrationFile{Rel: rel, Content: data, Missing: !ok}
}

// integrationContent is what one harness gets. The hook and plugin assets come from the
// installed release, so a thin harness file is exactly the one that release shipped; a skill
// stub fills in where the release carries no file.
func integrationContent(home, harness string) []IntegrationFile {
	switch harness {
	case "Claude Code":
		return []IntegrationFile{
			assetFile(home, "skills/walkie/SKILL.md", "SKILL.md", WalkieSkillStub),
			assetFile(home, "hooks/walkie-ask-guard.sh", "integrations/claude/walkie-ask-guard.sh", hookStub),
			assetFile(home, "hooks/walkie-watch-guard.sh", "integrations/claude/walkie-watch-guard.sh", watchGuardStub),
			assetFile(home, "hooks/walkie-resume-hint.sh", "integrations/claude/walkie-resume-hint.sh", resumeHintStub),
			assetFile(home, "hooks/walkie-channel-hint.sh", "integrations/claude/walkie-channel-hint.sh", channelHintStub),
			assetFile(home, "hooks/walkie-permission-guard.sh", "integrations/claude/walkie-permission-guard.sh", permissionGuardStub),
			assetFile(home, "hooks/walkie-harness-event.sh", "integrations/claude/walkie-harness-event.sh", claudeHarnessEventStub),
			assetFile(home, "hooks/walkie-skill-seen.sh", "integrations/claude/walkie-skill-seen.sh", skillSeenStub),
		}
	case "Codex":
		skill := assetFile(home, ".agents/skills/walkie/SKILL.md", "SKILL.md", WalkieSkillStub)
		skill.Home = true
		return []IntegrationFile{
			skill,
			assetFile(home, "hooks/walkie-ask-guard.sh", "integrations/codex/walkie-ask-guard.sh", hookStub),
			assetFile(home, "hooks/walkie-permission-guard.sh", "integrations/codex/walkie-permission-guard.sh", permissionGuardStub),
			assetFile(home, "hooks/walkie-harness-event.sh", "integrations/codex/walkie-harness-event.sh", codexHarnessEventStub),
		}
	case "omp":
		// omp and pi load the same shared folder, so the skill is theirs together. Each loads
		// extensions from its own folder: omp from ~/.omp, pi from ~/.pi.
		extension := assetFile(home, ".omp/agent/extensions/walkie.ts", "integrations/omp/walkie.ts", OmpExtensionStub)
		extension.Home = true
		return []IntegrationFile{assetFile(home, "skills/walkie/SKILL.md", "SKILL.md", WalkieSkillStub), extension}
	case "pi":
		extension := assetFile(home, ".pi/agent/extensions/walkie.ts", "integrations/pi/walkie.ts", piExtensionStub)
		extension.Home = true
		return []IntegrationFile{assetFile(home, "skills/walkie/SKILL.md", "SKILL.md", WalkieSkillStub), extension}
	case "OpenCode":
		skill := assetFile(home, ".agents/skills/walkie/SKILL.md", "SKILL.md", WalkieSkillStub)
		skill.Home = true
		return []IntegrationFile{skill, assetFile(home, "plugins/walkie.ts", "integrations/opencode/walkie.ts", openCodePluginStub)}
	}
	return nil
}

// hookStub is the hook a release-less checkout gets: it runs the application's guard.
const hookStub = "#!/bin/sh\nexec walkie ask-guard\n"

// watchGuardStub and resumeHintStub stand in for the two hooks that keep a watcher alive,
// and channelHintStub for the one that keeps the channel on WhatsApp, the way hookStub does
// for the ask guard.
const watchGuardStub = "#!/bin/sh\nexec walkie watch-guard\n"
const resumeHintStub = "#!/bin/sh\nexec walkie resume-hint\n"
const channelHintStub = "#!/bin/sh\nexec walkie channel-hint\n"

// skillSeenStub stands in for the hook that notes each skill a Claude Code agent loads.
const skillSeenStub = "#!/bin/sh\nexec walkie skill-seen\n"

// permissionGuardStub stands in for the hook that asks a permission prompt on WhatsApp.
const permissionGuardStub = "#!/bin/sh\nexec walkie permission-guard\n"

// claudeHarnessEventStub and codexHarnessEventStub stand in for the hooks that tell the user
// on WhatsApp when the harness stops on an error. Each names its own harness and event.
const claudeHarnessEventStub = "#!/bin/sh\nexec walkie harness-event --harness \"Claude Code\" --from StopFailure\n"
const codexHarnessEventStub = "#!/bin/sh\nexec walkie harness-event --harness Codex --from PostModelRequest\n"

// OmpExtensionStub is what omp gets when the release carries no extension. It is only a
// pointer, like the OpenCode one, and a refresh never writes it over a real file. The empty
// default export is there because omp wants a function and complains on every start without one.
const OmpExtensionStub = "// walkie for omp: see integrations/omp/walkie.ts in the release\nexport default function () {}\n"

// piExtensionStub is what pi gets when the release carries no extension. It is only a pointer
// too, and a refresh never writes it over a real file. pi also wants a default export that is
// a function.
const piExtensionStub = "// walkie for pi: see integrations/pi/walkie.ts in the release\nexport default function () {}\n"

// VersionAsset reads one file of the installed version. The second value is false when the
// version does not carry that file, so a caller can tell a missing file from its content.
func VersionAsset(home, rel string) (string, bool) {
	versions := releases.AppVersionsDir(home)
	// The running version decides: a newer folder left on disk after a rollback or a
	// refused update must never hand its files to an older binary.
	state, err := releases.ReadUpdateState(home)
	if err != nil {
		// A bad record gives no running version, and guessing one could hand out the files of
		// the wrong release. The install path has already stopped on this error.
		return "", false
	}
	if current := state.Current; current != "" {
		data, err := os.ReadFile(filepath.Join(versions, current, filepath.FromSlash(rel)))
		if err != nil {
			return "", false
		}
		return string(data), true
	}
	entries, err := os.ReadDir(versions)
	if err != nil {
		return "", false
	}
	names := namesOf(entries)
	// The newest version first, compared as numbers so 10.0.0 beats 9.0.0.
	sort.Slice(names, func(i, j int) bool { return releases.NewerVersion(names[i], names[j]) })
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(versions, name, filepath.FromSlash(rel)))
		if err == nil {
			return string(data), true
		}
	}
	return "", false
}

// namesOf is the folder names of a directory listing.
func namesOf(entries []os.DirEntry) []string {
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	return out
}

// IntegrationRoot is where one harness keeps what walkie may touch, under the user's home.
func IntegrationRoot(harness, home string) string {
	switch harness {
	case "Claude Code":
		return filepath.Join(home, ".claude")
	case "Codex":
		return filepath.Join(home, ".codex")
	case "omp", "pi":
		return filepath.Join(home, ".agents")
	case "OpenCode":
		return filepath.Join(home, ".config", "opencode")
	}
	return ""
}

// HarnessNamesInInstallOrder is every harness the installer knows, in a stable order.
var HarnessNamesInInstallOrder = []string{"Claude Code", "Codex", "omp", "pi", "OpenCode"}

// DetectHarnesses is the harnesses whose own folder exists on this machine.
func DetectHarnesses(home string) []string {
	var found []string
	for _, h := range HarnessNamesInInstallOrder {
		if root := IntegrationRoot(h, home); root != "" {
			if st, err := os.Stat(root); err == nil && st.IsDir() {
				found = append(found, h)
			}
		}
	}
	return found
}

// integrationWrite is one file the plan will write.
type integrationWrite struct {
	Path      string
	Content   string
	Harnesses []string
	// Missing is true when Content is a built-in stand-in for an asset the version lacks.
	Missing bool
}

// integrationPlan is what an install would change, worked out before anything is written.
type integrationPlan struct {
	Writes []integrationWrite
	// Keep is the files walkie owns that this selection leaves alone.
	Keep []string
}

// IntegrationTargets is every file the selected harnesses get, keyed by absolute path. A
// file two harnesses share is one target that lists both.
func IntegrationTargets(home string, selected []string) (map[string]*integrationWrite, error) {
	byPath := map[string]*integrationWrite{}
	references, err := SkillReferences(home)
	if err != nil {
		return nil, err
	}
	for _, harness := range selected {
		files := integrationContent(home, harness)
		if len(files) == 0 {
			return nil, fmt.Errorf("unknown harness %q", harness)
		}
		for _, core := range files {
			if filepath.Base(core.Rel) == "SKILL.md" {
				for _, ref := range references {
					ref.Rel = filepath.Join(filepath.Dir(core.Rel), ref.Rel)
					ref.Home = core.Home
					files = append(files, ref)
				}
			}
		}
		for _, file := range files {
			base := IntegrationRoot(harness, home)
			if file.Home {
				base = home
			}
			path := filepath.Join(base, file.Rel)
			if skillCorePath(path) != "" {
				if err := safeSkillDestination(home, path); err != nil {
					return nil, err
				}
			}
			if w, ok := byPath[path]; ok {
				w.Harnesses = append(w.Harnesses, harness)
				continue
			}
			byPath[path] = &integrationWrite{Path: path, Content: file.Content, Harnesses: []string{harness}, Missing: file.Missing}
		}
	}
	return byPath, nil
}

// planIntegrations works out the writes for one selection, and refuses a selection it cannot
// own cleanly.
func planIntegrations(home string, selected []string) (integrationPlan, error) {
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		return integrationPlan{}, err
	}
	var plan integrationPlan
	byPath, err := IntegrationTargets(home, selected)
	if err != nil {
		return integrationPlan{}, err
	}
	// Anything already at a target path must be walkie's, or the ownership is ambiguous.
	for _, w := range byPath {
		if _, err := os.Stat(w.Path); err != nil {
			continue
		}
		entry, known := manifest.Files[w.Path]
		if !known {
			return integrationPlan{}, fmt.Errorf("%s already exists and was not installed by walkie; refusing to overwrite it", w.Path)
		}
		// A file someone edited is no longer walkie's: replacing it would discard their edit.
		if data, readErr := os.ReadFile(w.Path); readErr == nil && DigestOf(string(data)) != entry.Digest {
			return integrationPlan{}, fmt.Errorf("%s was edited after walkie installed it; refusing to overwrite it", w.Path)
		}
	}
	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sortIntegrationPaths(paths)
	for _, p := range paths {
		plan.Writes = append(plan.Writes, *byPath[p])
	}
	for path := range manifest.Files {
		if _, ok := byPath[path]; !ok {
			plan.Keep = append(plan.Keep, path)
		}
	}
	sort.Strings(plan.Keep)
	return plan, nil
}

// applyIntegrations writes the plan and records what it wrote. A repeat install writes the
// same bytes and changes nothing.
func applyIntegrations(home string, selected []string) ([]string, error) {
	plan, err := planIntegrations(home, selected)
	if err != nil {
		return nil, err
	}
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		return nil, err
	}
	written := make([]string, 0, len(plan.Writes))
	for _, w := range plan.Writes {
		if err := writeIntegration(home, &manifest, w); err != nil {
			return written, err
		}
		written = append(written, w.Path)
	}
	return written, nil
}

// writeIntegration writes one file and records it in the manifest, saving the record at
// once. The record must always describe the file: a file it does not describe is later
// refused as edited. So when the record cannot be saved, the old file comes back.
func writeIntegration(home string, manifest *IntegrationManifest, w integrationWrite) error {
	if err := os.MkdirAll(filepath.Dir(w.Path), 0700); err != nil {
		return err
	}
	// A journal still on disk was kept for a later run to settle. The journal holds one write,
	// so writing now would replace it and lose that note: wait until it is settled.
	if info, err := os.Lstat(pendingPath(home)); err == nil && info.Mode().IsRegular() {
		return fmt.Errorf("%s was left as it was: an earlier write is not recorded yet (%s); run `walkie install` again once the state folder can be written", w.Path, pendingPath(home))
	}
	old, readErr := os.ReadFile(w.Path)
	// The journal goes down before the rename: a kill after the rename then still leaves a
	// note that these bytes are walkie's, for the next run to record.
	entry := IntegrationEntry{Harnesses: w.Harnesses, Digest: DigestOf(w.Content)}
	wrote := false
	journal := func() error {
		if err := WritePending(home, PendingWrite{Path: w.Path, Harnesses: w.Harnesses, Digest: entry.Digest}); err != nil {
			return fmt.Errorf("the integration record could not be written, so %s was left as it was: %v", w.Path, err)
		}
		wrote = true
		return nil
	}
	if err := replaceWhole(w.Path, w.Content, journal); err != nil {
		// Only this write's own journal goes; the file was never replaced.
		if wrote {
			os.Remove(pendingPath(home))
		}
		return err
	}
	previous, known := manifest.Files[w.Path]
	manifest.Files[w.Path] = entry
	saveErr := SaveIntegrationManifest(home, *manifest)
	if saveErr == nil {
		// A journal that will not go away would hold up the next write until a run settles it,
		// and that run finds it already true.
		os.Remove(pendingPath(home))
		return nil
	}
	if known {
		manifest.Files[w.Path] = previous
	} else {
		delete(manifest.Files, w.Path)
	}
	var undoErr error
	switch {
	case readErr == nil:
		undoErr = replaceWhole(w.Path, string(old), nil)
	case errors.Is(readErr, fs.ErrNotExist):
		undoErr = os.Remove(w.Path)
	default:
		// The old bytes were never read, so there is nothing safe to put back.
		undoErr = fmt.Errorf("its old bytes could not be read: %v", readErr)
	}
	if undoErr != nil {
		// The journal stays: the new bytes are still there, and the next run can record them.
		return fmt.Errorf("the record could not be saved (%v), and %s could not be put back (%v); delete it before running walkie install", saveErr, w.Path, undoErr)
	}
	os.Remove(pendingPath(home))
	return fmt.Errorf("the record could not be saved, so %s was left as it was: %v", w.Path, saveErr)
}

// RenameFile moves a finished temp file over its target. A variable only so a test can make
// that last step fail.
var RenameFile = os.Rename

// replaceWhole writes content to a temp file beside path, then renames it over path, so
// path holds either its old bytes or all of the new ones, never half. The temp name starts
// with a dot and has no .sh or .ts ending, so no harness loads it. beforeRename, when set,
// runs once the new bytes are safe on disk and before they replace the old ones.
func replaceWhole(path, content string, beforeRename func() error) error {
	// A hook is run by its harness, so it must be executable; anything else is only read.
	mode := os.FileMode(0600)
	if strings.HasSuffix(path, ".sh") {
		mode = 0755
	}
	prefix := "." + filepath.Base(path) + ".tmp-"
	removeOldTemps(filepath.Dir(path), prefix)
	f, err := os.CreateTemp(filepath.Dir(path), prefix)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil && beforeRename != nil {
		err = beforeRename()
	}
	if err == nil {
		err = RenameFile(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// RefreshIntegrations brings the files walkie installed up to the running version, one file
// at a time. It only relocates the owned legacy Codex skill; every other target must
// already be recorded. Every file it skips or fails on comes back as one warning line.
func RefreshIntegrations(home string) []string {
	unlock, err := lockIntegrations(home)
	if err != nil {
		// The refresh runs inside walkie update, which cannot be run again just to refresh.
		return []string{fmt.Sprintf("the integrations were not refreshed: %v; run `walkie install` to try again", err)}
	}
	defer unlock()
	SettlePending(home)
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		return []string{fmt.Sprintf("the integrations were not refreshed: %v; run `walkie install` to try again", err)}
	}
	// The harnesses are the ones the manifest already knows; the refresh adds no new one.
	seen := map[string]bool{}
	var harnesses []string
	for _, entry := range manifest.Files {
		for _, h := range entry.Harnesses {
			if !seen[h] && IntegrationRoot(h, home) != "" {
				seen[h] = true
				harnesses = append(harnesses, h)
			}
		}
	}
	if len(harnesses) == 0 {
		return nil
	}
	sort.Strings(harnesses)
	if _, err := migrateCodexSkill(home, harnesses, true); err != nil {
		return []string{err.Error()}
	}
	manifest, err = ReadIntegrationManifest(home)
	if err != nil {
		return []string{fmt.Sprintf("the integrations were not refreshed: %v", err)}
	}
	targets, err := IntegrationTargets(home, harnesses)
	if err != nil {
		return []string{fmt.Sprintf("the integrations were not refreshed: %v; run `walkie install` to try again", err)}
	}
	paths := make([]string, 0, len(targets))
	for p := range targets {
		paths = append(paths, p)
	}
	sortIntegrationPaths(paths)
	var warnings []string
	blocked := blockedSkillBundles(targets, manifest)
	// The hooks this refresh writes for the first time; only they get settings entries.
	var newHooks []string
	for _, path := range paths {
		w := *targets[path]
		core := skillCorePath(path)
		if reason := blocked[core]; reason != "" {
			if path == core {
				warnings = append(warnings, reason)
			}
			continue
		}
		entry, known := manifest.Files[path]
		_, statErr := os.Stat(path)
		exists := statErr == nil
		// A hook this version brings is new to a user who installed before it. Without it
		// the update would leave them short of a feature, so the refresh writes it. A hook
		// the version does not carry is not new, it is simply absent.
		newHook := !known && !exists && !w.Missing && isWiringHook(home, path)
		if !known && !newHook && (core == "" || path == core) {
			// Any other path walkie never wrote is not the refresh's to create; one that
			// holds a file is somebody else's.
			if exists {
				warnings = append(warnings, fmt.Sprintf("%s already exists and was not installed by walkie; remove or restore that file before running `walkie install`", path))
			}
			continue
		}
		if w.Missing {
			warnings = append(warnings, fmt.Sprintf("%s was left as it is: the current version does not carry its file", path))
			continue
		}
		if exists {
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				// Not knowing what is in the file is not the same as it being edited.
				warnings = append(warnings, fmt.Sprintf("%s could not be read (%v); remove or restore that file before running `walkie install`", path, readErr))
				continue
			}
			if DigestOf(string(data)) != entry.Digest {
				warnings = append(warnings, fmt.Sprintf("%s was edited after walkie installed it; remove or restore that file before running `walkie install`", path))
				continue
			}
		}
		// The harnesses that own the file stay as the record has them.
		if known {
			w.Harnesses = entry.Harnesses
		}
		if err := writeIntegration(home, &manifest, w); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s could not be refreshed (%v); run `walkie install` to try again", path, err))
			if core != "" {
				blocked[core] = fmt.Sprintf("%s was left as it is: a required reference could not be written", core)
			}
			continue
		}
		if newHook {
			newHooks = append(newHooks, path)
		}
	}
	return append(warnings, wireNewHooks(home, harnesses, newHooks)...)
}

// wireNewHooks adds the settings entries for the hooks this refresh just wrote, and gives
// walkie's own entries of these harnesses that still have an old matcher the new one. It only
// writes a settings file that already runs another walkie hook: that entry is the yes the user
// gave walkie at install, and the refresh cannot ask again. Hooks walkie wrote before are
// left alone, so an entry the user took out on purpose stays out.
func wireNewHooks(home string, harnesses, hooks []string) []string {
	rowsOf := map[string][]Row{}
	var files []string
	for _, row := range Table {
		path := filepath.Join(home, row.SettingsRel)
		oldMatcher := slices.Contains(harnesses, row.Harness) && oldMatcherCount(home, path, row) > 0
		if !slices.Contains(hooks, filepath.Join(home, row.Hook)) && !oldMatcher {
			continue
		}
		if _, ok := rowsOf[path]; !ok {
			files = append(files, path)
		}
		rowsOf[path] = append(rowsOf[path], row)
	}
	var lines []string
	for _, path := range files {
		if reason := noWiringYes(home, path, hooks); reason != "" {
			lines = append(lines, fmt.Sprintf("%s does not run the new walkie hooks yet: %s; run `walkie install` to wire them", path, reason))
			continue
		}
		done, err := WriteHookWiring(home, path, rowsOf[path], nil, time.Now())
		if err != nil {
			lines = append(lines, fmt.Sprintf("%v; run `walkie install` to wire the new walkie hooks", err))
			continue
		}
		if done.Changes > 0 {
			lines = append(lines, fmt.Sprintf("hooks %s: %s, backup %s", path, ChangeCount(done.Changes), done.Backup))
		}
	}
	return lines
}

// noWiringYes says why walkie may not add to the settings file at path, or "" when it may:
// the file reads, is not a link, and runs a walkie hook other than the new ones.
func noWiringYes(home, path string, newHooks []string) string {
	if isSymlink(path) {
		return SymlinkReason
	}
	byEvent, reason := readHookCommands(home, path)
	if reason != "" {
		return reason
	}
	for _, row := range Table {
		hook := filepath.Join(home, row.Hook)
		if filepath.Join(home, row.SettingsRel) != path || slices.Contains(newHooks, hook) {
			continue
		}
		for _, commands := range byEvent {
			if slices.Contains(commands, hook) {
				return ""
			}
		}
	}
	return "it runs no walkie hook, so walkie was never told it may change it"
}

// removeIntegrations takes out the files of harnesses no longer selected. A file shared with
// a harness that is still selected stays; a file someone else changed is left alone.
func removeIntegrations(home string, stillSelected []string) ([]string, error) {
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		return nil, err
	}
	selected := map[string]bool{}
	for _, h := range stillSelected {
		selected[h] = true
	}
	var removed []string
	for path, entry := range manifest.Files {
		keep := false
		for _, h := range entry.Harnesses {
			if selected[h] {
				keep = true
			}
		}
		if keep {
			continue
		}
		data, err := os.ReadFile(path)
		if err == nil && DigestOf(string(data)) != entry.Digest {
			// Someone edited it: walkie no longer owns these bytes, so it leaves them.
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return removed, err
		}
		delete(manifest.Files, path)
		removed = append(removed, path)
	}
	if err := SaveIntegrationManifest(home, manifest); err != nil {
		return removed, err
	}
	return removed, nil
}

// ManifestPath is where the ownership record lives, outside any harness folder.
func ManifestPath(home string) string {
	return filepath.Join(home, ".local", "state", "walkie", "integrations.json")
}

// ReadIntegrationManifest reads the ownership record, refusing one it cannot trust.
func ReadIntegrationManifest(home string) (IntegrationManifest, error) {
	manifest := IntegrationManifest{Version: 1, Files: map[string]IntegrationEntry{}}
	data, err := os.ReadFile(ManifestPath(home))
	if err != nil {
		if os.IsNotExist(err) {
			return manifest, nil
		}
		return manifest, err
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return manifest, fmt.Errorf("the integration record is unreadable: %v", err)
	}
	if manifest.Files == nil {
		manifest.Files = map[string]IntegrationEntry{}
	}
	return manifest, nil
}

// SaveIntegrationManifest writes the record atomically.
func SaveIntegrationManifest(home string, manifest IntegrationManifest) error {
	manifest.Version = 1
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	path := ManifestPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := statedir.WriteFile(tmp, string(data)+"\n"); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DigestOf is the sha256 of one file's bytes, in hex.
func DigestOf(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// WalkieSkillStub is the skill a harness gets: it points at the application, nothing else.
// The backticks markdown needs are written as \x60 so the text can stay one Go string.
var WalkieSkillStub = strings.ReplaceAll("---\n"+
	"name: walkie\n"+
	"description: Use when the user types /walkie or asks to send, watch, list or stop a WhatsApp session.\n"+
	"---\n"+
	"\n"+
	"# walkie\n"+
	"\n"+
	"The walkie application owns the session, the group and the daemon. Call it:\n"+
	"\n"+
	"- BACKwalkie startBACK starts a session and prints its number.\n"+
	"- BACKwalkie watch <n>BACK hands the next replies of session n to this agent.\n"+
	"- BACKwalkie send <n> \"<text>\"BACK sends to the session's group.\n"+
	"- BACKwalkie replies <n> accepted <id>BACK confirms one handed-over reply.\n"+
	"- BACKwalkie stop <n>BACK stops its watcher; BACKwalkie prune [all] [--yes]BACK lists the sessions that can never run again and removes them with --yes; all --yes removes every session, live or dead.\n"+
	"\n"+
	"Never retry a group creation the daemon refused: read BACKwalkie group-create statusBACK and report\n"+
	"what it says instead.\n", "BACK", "\x60")

// openCodePluginStub is the OpenCode plugin the installer writes. It is the one from the
// release, kept here so a test can compare bytes.
var openCodePluginStub = "// walkie for OpenCode: see integrations/opencode/walkie.ts in the release\n"

// errNoHarness is an install with nothing selected.
var errNoHarness = errors.New("no harness selected; nothing to integrate")

// InstallIntegrations is the whole operation: plan, apply, then remove what is no longer
// selected. It refuses a selection with nothing in it.
func InstallIntegrations(home string, selected []string) (written, removed []string, err error) {
	if len(selected) == 0 {
		return nil, nil, errNoHarness
	}
	for _, h := range selected {
		if IntegrationRoot(h, home) == "" {
			return nil, nil, fmt.Errorf("unknown harness %q", h)
		}
	}
	unlock, err := lockIntegrations(home)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	SettlePending(home)
	migrated, err := migrateCodexSkill(home, selected, false)
	if err != nil {
		return nil, nil, err
	}
	written, err = applyIntegrations(home, selected)
	if err != nil {
		return written, migrated, err
	}
	removed, err = removeIntegrations(home, selected)
	return written, append(migrated, removed...), err
}

// migrateCodexSkill runs under the integration lock and keeps the old record until
// its replacement is recorded and the old file is gone, so a later run can finish.
func migrateCodexSkill(home string, selected []string, refresh bool) ([]string, error) {
	home = filepath.Clean(home)
	old := filepath.Join(home, ".codex/skills/walkie/SKILL.md")
	dest := filepath.Join(home, ".agents/skills/walkie/SKILL.md")
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		return nil, err
	}
	targets, err := IntegrationTargets(home, selected)
	if err != nil || targets[dest] == nil {
		return nil, err
	}
	entry, known := manifest.Files[old]
	_, statErr := os.Lstat(old)
	if !known && os.IsNotExist(statErr) {
		return nil, nil
	}
	fail := func(path, why string) error {
		return fmt.Errorf("%s: duplicate skill migration incomplete: %s", path, why)
	}
	if !known || len(entry.Harnesses) != 1 || entry.Harnesses[0] != "Codex" {
		return nil, fail(old, "not recorded as an owned Codex skill")
	}
	check := func(path string, allowMissing bool) error {
		if err := regularSkillPath(home, path); err != nil {
			return fail(path, err.Error())
		}
		body, err := os.ReadFile(path)
		if os.IsNotExist(err) && allowMissing {
			return nil
		}
		if err != nil {
			return fail(path, err.Error())
		}
		recorded, owned := manifest.Files[path]
		if !owned || DigestOf(string(body)) != recorded.Digest {
			return fail(path, "unmanaged or edited skill; leaving it unchanged")
		}
		return nil
	}
	for _, path := range []string{old, dest} {
		if err := check(path, true); err != nil {
			return nil, err
		}
	}
	w := *targets[dest]
	if refresh && w.Missing {
		return nil, fail(dest, "the current version does not carry its skill")
	}
	// Migration publishes the core too, so it must prepare the same dependencies first.
	var refs []string
	for path := range targets {
		if path != dest && skillCorePath(path) == dest {
			if err := check(path, true); err != nil {
				return nil, err
			}
			refs = append(refs, path)
		}
	}
	sortIntegrationPaths(refs)
	for _, path := range refs {
		if err := writeIntegration(home, &manifest, *targets[path]); err != nil {
			return nil, fail(path, err.Error())
		}
	}
	if err := writeIntegration(home, &manifest, w); err != nil {
		return nil, fail(dest, err.Error())
	}
	// A user edit during the write must not cost them their remaining usable skill.
	if err := check(dest, false); err != nil {
		return nil, err
	}
	if err := check(old, true); err != nil {
		return nil, err
	}
	if err := os.Remove(old); err != nil && !os.IsNotExist(err) {
		return nil, fail(old, err.Error())
	}
	delete(manifest.Files, old)
	if err := SaveIntegrationManifest(home, manifest); err != nil {
		return nil, fail(old, err.Error())
	}
	return []string{old}, nil
}

// Skill relocation and legacy journal recovery must not follow user-created links.
func regularSkillPath(home, path string) error {
	for current := path; current != filepath.Clean(home); current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || (current != path && !info.IsDir()) || (current == path && !info.Mode().IsRegular()) {
			return fmt.Errorf("%s is not a regular skill file or directory", current)
		}
	}
	return nil
}

// pendingPath is the journal of the one integration write in flight. It sits beside the
// record, so a write killed after its rename can still be recorded by the next run.
func pendingPath(home string) string {
	return filepath.Join(filepath.Dir(ManifestPath(home)), "integrations.pending.json")
}

// PendingWrite is the one integration write in flight: where it goes, whose it is, and the
// digest of the bytes walkie is about to put there.
type PendingWrite struct {
	Path      string   `json:"path"`
	Harnesses []string `json:"harnesses"`
	Digest    string   `json:"digest"`
}

// WritePending writes the journal whole, through a temp file and a rename, like the record.
func WritePending(home string, p PendingWrite) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	path := pendingPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := statedir.WriteFile(tmp, string(data)+"\n"); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SettlePending finishes the record of a write that was killed after its rename. Only bytes
// that are exactly what walkie meant to write are recorded; anything else leaves the record
// as it is. A record that cannot be read or saved keeps the journal for a later run.
func SettlePending(home string) {
	data, err := os.ReadFile(pendingPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		// A journal that cannot be read can never be settled, and keeping it would hold up
		// every later write.
		os.Remove(pendingPath(home))
		return
	}
	var p PendingWrite
	if json.Unmarshal(data, &p) != nil || p.Path == "" {
		os.Remove(pendingPath(home))
		return
	}
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		return
	}
	// Only a file walkie installs for those harnesses may be recorded: anything else would
	// let a journal hand walkie a file it never wrote, which a later install could remove.
	// A harness this binary does not know (a newer version's) has no targets here; the ones
	// it knows still decide.
	var known []string
	for _, h := range p.Harnesses {
		if IntegrationRoot(h, home) != "" {
			known = append(known, h)
		}
	}
	targets, err := IntegrationTargets(home, known)
	// An older version may have stopped after writing the former Codex target.
	legacyCodex := p.Path == filepath.Join(home, ".codex/skills/walkie/SKILL.md") &&
		len(p.Harnesses) == 1 && p.Harnesses[0] == "Codex" && regularSkillPath(home, p.Path) == nil
	if err != nil || (targets[p.Path] == nil && !legacyCodex) {
		os.Remove(pendingPath(home))
		return
	}
	if body, err := os.ReadFile(p.Path); err == nil && DigestOf(string(body)) == p.Digest {
		manifest.Files[p.Path] = IntegrationEntry{Harnesses: p.Harnesses, Digest: p.Digest}
		if SaveIntegrationManifest(home, manifest) != nil {
			return
		}
	}
	os.Remove(pendingPath(home))
}

// removeOldTemps takes away temp files an earlier, killed write of the same target left in
// dir. Only plain files whose names are exactly prefix followed by digits go: that is what
// os.CreateTemp makes. A folder or a link with such a name stays.
func removeOldTemps(dir, prefix string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), prefix)
		notDigit := func(r rune) bool { return r < '0' || r > '9' }
		if !ok || rest == "" || strings.ContainsFunc(rest, notDigit) || !e.Type().IsRegular() {
			continue
		}
		os.Remove(filepath.Join(dir, e.Name()))
	}
}

// integrationLockPath is the lock that lets one walkie at a time change the integration
// files. It sits beside the record and the journal it protects.
func integrationLockPath(home string) string {
	return filepath.Join(filepath.Dir(ManifestPath(home)), "integrations.lock")
}

// integrationLockWait is how long a second walkie waits for the first to finish. A variable
// only so a test does not wait half a minute.
var integrationLockWait = 30 * time.Second

// errIntegrationsBusy is what a second walkie says when the first one keeps the lock.
var errIntegrationsBusy = errors.New("another walkie is changing the integration files right now; try again in a moment")

// lockIntegrations takes the integration lock, waiting for another walkie to finish, and
// gives the release back. A file system that cannot lock is refused, so two walkies never
// change the files at once without knowing it.
func lockIntegrations(home string) (func(), error) {
	path := integrationLockPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("cannot take the integration lock: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot take the integration lock: %w", err)
	}
	deadline := time.Now().Add(integrationLockWait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			f.Close()
			return nil, fmt.Errorf("cannot take the integration lock %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, errIntegrationsBusy
		}
		time.Sleep(20 * time.Millisecond)
	}
}
