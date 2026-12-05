package sonarr

import (
	"reflect"
	"testing"

	"github.com/artyomsv/marauder/backend/internal/domain"
)

func TestFileEpisodeNumbers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		season int
		want   []int
	}{
		{"Show.S01E06.1080p.mkv", 1, []int{6}},
		{"Show - 1x06 - Title.mkv", 1, []int{6}},
		{"Season 1/E06.mkv", 1, []int{6}},
		{"Season 2/E06.mkv", 1, nil},
		{"E06.mkv", 1, nil},
		{"Show.S01E06E07.mkv", 1, []int{6, 7}},
		{"Show.S01E06-07.mkv", 1, []int{6, 7}},
		{"Show.S02E06.mkv", 1, nil},
		{"Unknown.mkv", 1, nil},
	} {
		got, ok := FileEpisodeNumbers(tc.name, tc.season)
		if (tc.want != nil) != ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q => %v %v, want %v", tc.name, got, ok, tc.want)
		}
	}
}

func TestSkipImportedFilesMixedEpisode(t *testing.T) {
	eps := []Episode{{SeasonNumber: 1, EpisodeNumber: 1, HasFile: true, EpisodeFileID: 11}, {SeasonNumber: 1, EpisodeNumber: 2, HasFile: false}}
	files := []domain.TorrentFile{{Path: "Show.S01E01.mkv"}, {Path: "Show.S01E01E02.mkv"}, {Path: "Show.S01E02.mkv"}}
	skip, ok := SkipImportedFiles(files, 1, eps)
	if !ok || !reflect.DeepEqual(skip, files[:1]) {
		t.Fatalf("skip=%v ok=%v", skip, ok)
	}
	files = append(files, domain.TorrentFile{Path: "mystery.mkv"})
	if _, ok := SkipImportedFiles(files, 1, eps); ok {
		t.Fatal("unknown file must stop automatic selection")
	}
}
