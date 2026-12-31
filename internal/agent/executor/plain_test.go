package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestPlainRunnerMaintenanceUnsupported(t *testing.T) {
	r := PlainRunner{RepoPath: "repo"}
	_, err := r.RunMaintenance(context.Background(), OpCheck)
	if err == nil || !strings.Contains(err.Error(), "not supported for plain backups") {
		t.Fatalf("err = %v, want not-supported error", err)
	}
}

func TestPlainRootsRejectsOverlappingDestinationsBeforeSync(t *testing.T) {
	for _, dirs := range [][]string{nil, {""}, {"/"}, {"."}, {".."}, {"/one/data", "/two/data/"}, {"/one/Data", "/two/data"}} {
		if _, err := plainRoots(dirs); err == nil {
			t.Errorf("accepted ambiguous backup roots: %q", dirs)
		}
	}
	roots, err := plainRoots([]string{"/var/My Docs/", "/srv/docs-archive"})
	if err != nil || !slices.Equal(roots, []string{"My Docs", "docs-archive"}) {
		t.Fatalf("roots = %q, err = %v", roots, err)
	}
	for _, p := range []string{"", "/", "/My Docs/../elsewhere", "My Docs//a", `My Docs\..\a`, "docs", "//My Docs", "My Docs2/f"} {
		if _, err := plainSnapshotPath(p, roots); err == nil {
			t.Errorf("accepted invalid selection %q", p)
		}
	}
}

func TestPlainMarkerErrorsAreNotEmptySnapshots(t *testing.T) {
	for _, code := range []int{3, 4, 5, 7} {
		dir := t.TempDir()
		writeFakeRclone(t, dir, fakeResticScript{Exit: code, Stderr: "marker error"})
		prependPath(t, dir)
		snaps, err := (PlainRunner{}).ListSnapshots(context.Background())
		if code == 3 || code == 4 {
			if len(snaps) != 0 || err != nil {
				t.Fatalf("missing marker: %+v, %v", snaps, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "marker error") {
			t.Fatalf("exit %d: %v", code, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (PlainRunner{}).ListSnapshots(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled cat: %v", err)
	}
}

// Exercise real rclone command semantics without a network backend.
func TestPlainRunnerLocalRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("rclone"); testing.Short() || err != nil || runtime.GOOS == "windows" {
		t.Skip("requires a local Linux rclone binary")
	}
	ctx := context.Background()
	base := t.TempDir()
	conf := filepath.Join(base, "test config.conf")
	if err := os.WriteFile(conf, []byte("[vaultfleet]\ntype = local\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCLONE_CONFIG_VAULTFLEET_TYPE", "local")
	r := PlainRunner{RcloneConfPath: conf, RepoPath: filepath.Join(base, "remote repo"), RcloneExtraArgs: map[string]string{"transfers": "1", "retries": "1"}}
	dir := filepath.Join(base, "My Docs")
	if err := os.MkdirAll(filepath.Join(dir, "sub", "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sub/one file", "sub/two", "unrelated", "omit.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.InitRepo(ctx); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(base, "second")
	if err := os.Mkdir(second, 0700); err != nil {
		t.Fatal(err)
	}
	dirs := []string{dir, second}
	excludes := []string{"*.tmp"}
	old, err := r.RunBackup(ctx, dirs, excludes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunBackup(ctx, []string{dir, filepath.Join(base, "absent")}, nil); err == nil {
		t.Fatal("accepted missing source")
	}
	if snaps, err := r.ListSnapshots(ctx); err != nil || len(snaps) != 1 || snaps[0].ID != old {
		t.Fatalf("preflight changed previous marker: %v, %v", snaps, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub/two"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if _, err := r.RunBackupWithProgress(cancelCtx, dirs, excludes, func(p BackupProgress) {
		if p.FilesDone == 1 {
			cancel()
		}
	}); err == nil {
		t.Fatal("cancelled backup succeeded")
	}
	if _, err := r.ListSnapshots(ctx); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("cancelled mirror still advertised: %v", err)
	}
	id, err := r.RunBackup(ctx, dirs, excludes)
	if err != nil {
		t.Fatal(err)
	}
	if id == old {
		t.Fatal("retry reused previous snapshot ID")
	}
	if err := os.MkdirAll(filepath.Join(r.RepoPath, "data", "stale"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.LsSnapshot(ctx, old); err == nil {
		t.Fatal("browsed stale snapshot")
	}
	entries, err := r.LsSnapshot(ctx, id, "My Docs/sub")
	if err != nil || !slices.ContainsFunc(entries, func(e SnapshotFileEntry) bool { return e.Path == "My Docs/sub/one file" }) {
		t.Fatalf("subtree listing = %+v, err = %v", entries, err)
	}
	target := filepath.Join(base, "restore")
	if err := r.RestoreSnapshot(ctx, old, target, nil); err == nil {
		t.Fatal("restored stale snapshot")
	}
	if err := r.RestoreSnapshot(ctx, id, target, []string{"/My Docs/sub/one file"}); err != nil {
		t.Fatal(err)
	}
	check := func(name, want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(target, name))
		if want == "" && errors.Is(err, os.ErrNotExist) {
			return
		}
		if want == "" || err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", name, data, err, want)
		}
	}
	check("My Docs/sub/one file", "sub/one file")
	check("My Docs/sub/two", "")
	check("My Docs/unrelated", "")
	if err := r.RestoreSnapshot(ctx, id, target, nil); err != nil {
		t.Fatal(err)
	}
	check("My Docs/sub/two", "changed")
	check("My Docs/unrelated", "unrelated")
	check("My Docs/omit.tmp", "")
	check("stale", "")
	for _, name := range []string{"My Docs/sub/empty", "second"} {
		if info, err := os.Stat(filepath.Join(target, name)); err != nil || !info.IsDir() {
			t.Fatalf("missing empty dir %q: %v", name, err)
		}
	}
}
