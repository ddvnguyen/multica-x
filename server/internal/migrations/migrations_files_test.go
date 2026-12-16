package migrations

import (
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func TestFilesApplyUpstreamThenFork(t *testing.T) {
	dir := realMigrationsDir(t)

	upstream, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	fork, err := filepath.Glob(filepath.Join(dir, "fork", "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(upstream)
	sort.Strings(fork)
	if len(fork) == 0 {
		t.Fatal("no fork migrations found; the fork directory must carry them")
	}

	wantUp := append(append([]string{}, upstream...), fork...)
	gotUp, err := filesInDir(dir, "up")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(versionsOf(gotUp), versionsOf(wantUp)) {
		t.Fatalf("Files(up) does not apply upstream files before fork files: got %d files, want %d", len(gotUp), len(wantUp))
	}

	wantDown := versionsOf(wantUp)
	sort.Sort(sort.Reverse(sort.StringSlice(wantDown)))
	gotDown, err := filesInDir(dir, "down")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(versionsOf(gotDown), wantDown) {
		t.Fatalf("Files(down) is not the exact reverse of Files(up): got %d files, want %d", len(gotDown), len(wantDown))
	}
}

func versionsOf(files []string) []string {
	versions := make([]string, len(files))
	for i, file := range files {
		versions[i] = ExtractVersion(file)
	}
	return versions
}
