package wiring

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"walkie/internal/releases"
)

// Use the same release as the core, including before an update state exists.
func skillVersionDir(home string) (string, error) {
	state, err := releases.ReadUpdateState(home)
	if err != nil {
		return "", err
	}
	if current := state.Current; current != "" {
		return filepath.Join(releases.AppVersionsDir(home), current), nil
	}
	entries, _ := os.ReadDir(releases.AppVersionsDir(home))
	names := namesOf(entries)
	sort.Slice(names, func(i, j int) bool { return releases.NewerVersion(names[i], names[j]) })
	for _, name := range names {
		dir := filepath.Join(releases.AppVersionsDir(home), name)
		if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil {
			return dir, nil
		}
	}
	return "", nil
}

func SkillReferences(home string) ([]IntegrationFile, error) {
	dir, err := skillVersionDir(home)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, nil
	}
	var files []IntegrationFile
	err = filepath.WalkDir(filepath.Join(dir, "references"), func(path string, entry fs.DirEntry, err error) error {
		if os.IsNotExist(err) && path == filepath.Join(dir, "references") {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("skill reference is a symlink: %s", path)
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".md" {
			return fmt.Errorf("skill reference must be a regular Markdown file: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		files = append(files, IntegrationFile{Rel: rel, Content: string(data)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	core, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if os.IsNotExist(err) && len(files) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := ValidateSkillLinks(string(core), files); err != nil {
		return nil, err
	}
	return files, nil
}

func skillCorePath(file string) string {
	marker := filepath.Join("skills", "walkie") + string(filepath.Separator)
	if i := strings.LastIndex(file, marker); i >= 0 {
		return filepath.Join(file[:i], marker, "SKILL.md")
	}
	return ""
}

func safeSkillDestination(home, file string) error {
	rel, err := filepath.Rel(home, file)
	if err != nil {
		return err
	}
	current := home
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("skill destination is a symlink: %s", current)
		}
	}
	return nil
}

// Put the core last so a failed reference write cannot publish broken links.
func sortIntegrationPaths(paths []string) {
	missing := map[string]bool{}
	for _, file := range paths {
		_, err := os.Lstat(file)
		missing[file] = os.IsNotExist(err)
	}
	sort.Slice(paths, func(i, j int) bool {
		a, b := paths[i] == skillCorePath(paths[i]), paths[j] == skillCorePath(paths[j])
		if a != b {
			return !a
		}
		// Create new dependencies before changing references the old core uses.
		if missing[paths[i]] != missing[paths[j]] {
			return missing[paths[i]]
		}
		return paths[i] < paths[j]
	})
}

func blockedSkillBundles(targets map[string]*integrationWrite, manifest IntegrationManifest) map[string]string {
	blocked := map[string]string{}
	for file := range targets {
		core := skillCorePath(file)
		if core == "" {
			continue
		}
		entry, known := manifest.Files[file]
		data, err := os.ReadFile(file)
		switch {
		case known && err == nil && DigestOf(string(data)) == entry.Digest:
		case !known && os.IsNotExist(err) && file != core:
		case known && os.IsNotExist(err) && file != core:
		default:
			blocked[core] = fmt.Sprintf("%s was left as it is: skill bundle file %s is unowned, edited, or unreadable; run `walkie install` after resolving it", core, file)
		}
		if _, owned := manifest.Files[core]; !owned {
			blocked[core] = fmt.Sprintf("%s was left as it is: its skill bundle is not installed", core)
		}
	}
	return blocked
}

var SkillLink = regexp.MustCompile(`\[[^\]]*\]\(([^)\s]+)\)`)

// References must stay inside the bundle even when linked from another reference.
func ValidateSkillLinks(core string, references []IntegrationFile) error {
	docs := map[string]string{"SKILL.md": core}
	for _, ref := range references {
		docs[filepath.ToSlash(ref.Rel)] = ref.Content
	}
	for name, text := range docs {
		for _, match := range SkillLink.FindAllStringSubmatch(text, -1) {
			link, err := url.Parse(match[1])
			if err != nil {
				return fmt.Errorf("invalid skill link in %s: %w", name, err)
			}
			if link.Scheme == "https" || link.Scheme == "http" || link.Scheme == "mailto" || match[1][0] == '#' {
				continue
			}
			target := path.Clean(path.Join(path.Dir(name), link.Path))
			if link.IsAbs() || strings.HasPrefix(link.Path, "/") || strings.Contains(link.Path, "\\") || !strings.HasPrefix(target, "references/") || path.Ext(target) != ".md" {
				return fmt.Errorf("unsafe skill reference %q in %s", match[1], name)
			}
			if _, ok := docs[target]; !ok {
				return fmt.Errorf("missing skill reference %q in %s", target, name)
			}
		}
	}
	return nil
}
