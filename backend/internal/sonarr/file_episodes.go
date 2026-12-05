package sonarr

import (
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/artyomsv/marauder/backend/internal/domain"
)

var (
	seasonEpisode    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})[ ._-]*e(\d{1,3})(.*)`)
	xEpisode         = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(\d{1,2})x(\d{1,3})(.*)`)
	bareEpisode      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])e(\d{1,3})(.*)`)
	parentSeason     = regexp.MustCompile(`(?i)(?:season|сезон|\bs)[ ._-]*(\d{1,2})(?:\b|[^0-9])`)
	continuedEpisode = regexp.MustCompile(`(?i)^(?:[ ._-]*e|[ ._-]*x)(\d{1,3})`)
	rangeEpisode     = regexp.MustCompile(`(?i)^[ ._-]*-[ ._-]*(?:e)?(\d{1,3})`)
)

// FileEpisodeNumbers returns a conservative match for a season file. A
// mismatch or ambiguous title returns false, which must keep the torrent
// paused. A multi-episode file is wanted if any of its episodes is missing.
func FileEpisodeNumbers(name string, season int) ([]int, bool) {
	base := strings.TrimSuffix(path.Base(strings.ReplaceAll(name, "\\", "/")), path.Ext(name))
	var match []string
	switch {
	case seasonEpisode.MatchString(base):
		match = seasonEpisode.FindStringSubmatch(base)
	case xEpisode.MatchString(base):
		match = xEpisode.FindStringSubmatch(base)
	case bareEpisode.MatchString(base):
		parent := parentSeason.FindStringSubmatch(path.Dir(strings.ReplaceAll(name, "\\", "/")))
		if parent == nil {
			return nil, false
		}
		folderSeason, _ := strconv.Atoi(parent[1])
		if folderSeason != season {
			return nil, false
		}
		m := bareEpisode.FindStringSubmatch(base)
		match = []string{m[0], strconv.Itoa(season), m[1], m[2]}
	default:
		return nil, false
	}
	s, errS := strconv.Atoi(match[1])
	first, errE := strconv.Atoi(match[2])
	if errS != nil || errE != nil || s != season || first < 1 {
		return nil, false
	}
	out := []int{first}
	rest := match[3]
	for {
		if next := continuedEpisode.FindStringSubmatchIndex(rest); next != nil && next[0] == 0 {
			n, _ := strconv.Atoi(rest[next[2]:next[3]])
			if n <= first || n > first+20 {
				return nil, false
			}
			out = append(out, n)
			first = n
			rest = rest[next[1]:]
			continue
		}
		if next := rangeEpisode.FindStringSubmatchIndex(rest); next != nil && next[0] == 0 {
			n, _ := strconv.Atoi(rest[next[2]:next[3]])
			if n <= first || n > first+20 {
				return nil, false
			}
			for i := first + 1; i <= n; i++ {
				out = append(out, i)
			}
			first = n
			rest = rest[next[1]:]
			continue
		}
		break
	}
	// A second independent episode marker later in a title is ambiguous.
	if seasonEpisode.MatchString(rest) || xEpisode.MatchString(rest) || bareEpisode.MatchString(rest) {
		return nil, false
	}
	return out, true
}

// SkipImportedFiles never treats a file as safe to skip without a positive
// mapping to Sonarr episode IDs and hasFile/episodeFileId confirmation.
func SkipImportedFiles(files []domain.TorrentFile, season int, episodes []Episode) ([]domain.TorrentFile, bool) {
	imported := map[int]bool{}
	known := map[int]bool{}
	for _, ep := range episodes {
		if ep.SeasonNumber == season && ep.EpisodeNumber > 0 {
			known[ep.EpisodeNumber] = true
			imported[ep.EpisodeNumber] = ep.HasFile && ep.EpisodeFileID > 0
		}
	}
	if len(known) == 0 {
		return nil, false
	}
	skip := make([]domain.TorrentFile, 0)
	for _, file := range files {
		numbers, ok := FileEpisodeNumbers(file.Path, season)
		if !ok {
			return nil, false
		}
		allImported := true
		for _, n := range numbers {
			if !known[n] {
				return nil, false
			}
			if !imported[n] {
				allImported = false
			}
		}
		if allImported {
			skip = append(skip, file)
		}
	}
	return skip, true
}
