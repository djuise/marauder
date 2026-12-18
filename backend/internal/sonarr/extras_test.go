package sonarr

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinkDocumentaryExtra(t *testing.T) {
	root := t.TempDir()
	download := filepath.Join(root, "downloads", "Pack")
	series := filepath.Join(root, "series", "Ayda")
	for _, dir := range []string{download, series} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	name := "Айда!.S01E09.Film.o.filme.1080.WEB-DL.x264.mkv"
	if !isDocumentaryExtra(name) || isDocumentaryExtra("Айда!.S01E08.mkv") {
		t.Fatal("documentary marker selection failed")
	}
	source := filepath.Join(download, name)
	if err := os.WriteFile(source, []byte("complete movie"), 0644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := linkDocumentaryExtra(root, source, series, int64(len("complete movie"))); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(series, "behind the scenes", name)
	a, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(dest)
	if err != nil || !os.SameFile(a, b) {
		t.Fatal("extra was not hardlinked")
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "complete movie" {
		t.Fatalf("Jellyfin file lost after torrent deletion: %q, %v", got, err)
	}
}

func TestLinkDocumentaryExtraRejectsUnsafeSources(t *testing.T) {
	root := t.TempDir()
	series := filepath.Join(root, "series")
	if err := os.Mkdir(series, 0755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.mkv")
	if err := os.WriteFile(outside, []byte("movie"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := linkDocumentaryExtra(root, outside, series, 5); err == nil {
		t.Fatal("outside root linked")
	}
	inside := filepath.Join(root, "movie.mkv")
	if err := os.WriteFile(inside, []byte("movie"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := linkDocumentaryExtra(root, inside, series, 6); err == nil {
		t.Fatal("incomplete file linked")
	}
	if err := os.Mkdir(filepath.Join(series, "behind the scenes"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(series, "behind the scenes", "movie.mkv"), []byte("different"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := linkDocumentaryExtra(root, inside, series, 5); err == nil {
		t.Fatal("existing extra overwritten")
	}
}

func TestExtraPathMappingAndIdentity(t *testing.T) {
	pathMap := "/downloads=/mnt/hdd-storage/downloads;/series=/mnt/hdd-storage/series"
	if got := remapSonarrPath("/downloads/Pack/extra.mkv", pathMap); got != "/mnt/hdd-storage/downloads/Pack/extra.mkv" {
		t.Fatal(got)
	}
	if got := remapSonarrPath("/downloads-other/extra.mkv", pathMap); got != "/downloads-other/extra.mkv" {
		t.Fatal(got)
	}
	if !candidateMatchesClientPath("/downloads/Pack/extra.mkv", "Pack/extra.mkv") || candidateMatchesClientPath("/downloads/Other/extra.mkv", "Pack/extra.mkv") || candidateMatchesClientPath("/downloads/Pack/extra.mkv", "../Pack/extra.mkv") {
		t.Fatal("unsafe candidate/file association")
	}
}
