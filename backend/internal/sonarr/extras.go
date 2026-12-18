package sonarr

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Documentary extras are deliberately narrow: an unlisted episode alone is
// not enough evidence that a video belongs in Jellyfin's extras directory.
func isDocumentaryExtra(name string) bool {
	if !isVideoFile(name) {
		return false
	}
	var normalized strings.Builder
	for _, r := range strings.ToLower(filepath.Base(name)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			normalized.WriteRune(r)
		} else {
			normalized.WriteByte(' ')
		}
	}
	value := strings.Join(strings.Fields(normalized.String()), " ")
	for _, marker := range []string{"film o filme", "фильм о фильме", "making of", "behind the scenes", "featurette"} {
		if strings.Contains(value, marker) {
			return true
		}
	}
	return false
}

func remapSonarrPath(name, pathMap string) string {
	for _, entry := range strings.Split(pathMap, ";") {
		parts := strings.SplitN(entry, "=", 2)
		if len(parts) != 2 || !filepath.IsAbs(parts[0]) || !filepath.IsAbs(parts[1]) {
			continue
		}
		from, to := filepath.Clean(parts[0]), filepath.Clean(parts[1])
		if name == from {
			return to
		}
		if strings.HasPrefix(name, from+string(filepath.Separator)) {
			return filepath.Join(to, strings.TrimPrefix(name, from+string(filepath.Separator)))
		}
	}
	return name
}

func candidateMatchesClientPath(candidate, client string) bool {
	clean := filepath.ToSlash(filepath.Clean(client))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(client) {
		return false
	}
	return strings.HasSuffix(filepath.ToSlash(filepath.Clean(candidate)), "/"+clean)
}

func withinMediaRoot(root, name string) (string, error) {
	if !filepath.IsAbs(name) {
		return "", errors.New("Sonarr path is not absolute")
	}
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == "." {
		return "", errors.New("Sonarr path is outside the configured media root")
	}
	return resolved, nil
}

// linkDocumentaryExtra exposes one fully downloaded file to Jellyfin without
// moving, copying over, or deleting either Sonarr or qBittorrent data.
func linkDocumentaryExtra(root, source, seriesDir string, expectedSize int64) error {
	if root == "" || seriesDir == "" || source == "" || expectedSize <= 0 {
		return errors.New("media root, Sonarr paths, or file size are missing")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("media root: %w", err)
	}
	source, err = withinMediaRoot(root, source)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	seriesDir, err = withinMediaRoot(root, seriesDir)
	if err != nil {
		return fmt.Errorf("series: %w", err)
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != expectedSize {
		return errors.New("download is not a complete regular file")
	}
	extraDir := filepath.Join(seriesDir, "behind the scenes")
	if err := os.Mkdir(extraDir, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	dirInfo, err := os.Lstat(extraDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("Jellyfin extras directory is not a regular directory")
	}
	dest := filepath.Join(extraDir, filepath.Base(source))
	if err := os.Link(source, dest); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		existing, statErr := os.Stat(dest)
		if statErr != nil || !os.SameFile(info, existing) {
			return errors.New("Jellyfin extra already exists with different content")
		}
	}
	return nil
}
