package protocol

import "testing"

func TestValidateRestorePaths(t *testing.T) {
	for _, p := range []string{"", "/", "///", "/.", "/var/..", "/var/../tmp", "tmp", " /tmp", "/tmp\nfolder", "/tmp\x00name"} {
		if ValidateRestorePaths(p, nil) == nil {
			t.Errorf("accepted destination %q", p)
		}
	}
	for _, p := range []string{"", "/", "relative", "/apps/*", "/apps/?", "/apps/[a]", "/a/../b"} {
		if ValidateRestorePaths("/restore", []string{p}) == nil {
			t.Errorf("accepted selection %q", p)
		}
	}
	if err := ValidateRestorePaths("/data/恢复 演练/", []string{"/srv/hello.txt", "/srv/资料/"}); err != nil {
		t.Fatal(err)
	}
}
