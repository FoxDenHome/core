package logins

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/FoxDenHome/core/foxcompute/internal/mactop"
	"github.com/FoxDenHome/core/foxcompute/internal/report"
)

func TestJobRuns(t *testing.T) {
	failed := errors.New("exit status 113")
	for _, c := range []struct {
		out       string
		err       error
		runs, bad bool
	}{
		{"user/60801/x = {\n\tactive count = 1\n\tstate = running\n\n\tsocket = {\n\t\tstate = gone\n\t}\n}\n", nil, true, false},
		{"user/60801/x = {\n\tstate = not running\n}\n", nil, false, false},
		{"Bad request.\nCould not find service \"x\" in domain for uid: 60801\n", failed, false, false},
		{"Could not find domain for uid: 60801\n", failed, false, false},
		{"Could not print domain: 1: Operation not permitted\n", failed, false, true}, // that ends nothing
		{"", nil, false, true},
	} {
		if runs, err := jobRuns(c.out, c.err); runs != c.runs || (err != nil) != c.bad {
			t.Errorf("%q: %v %v", c.out, runs, err)
		}
	}
}

func TestProcessesOf(t *testing.T) {
	got := processesOf(60801, `    1     0     0 Ss   /sbin/launchd
  400 60801 60801 SN   /usr/sbin/sshd
  401     0 60801 SN   /usr/bin/top
  402 60801 60801 Z    (gone)
  403   608   608 S    /bin/a
  404 60802 60802 S    /bin/60801
`)
	if want := []string{"400 /usr/sbin/sshd", "401 /usr/bin/top"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func TestMountsOf(t *testing.T) {
	got := mountsOf("foxcompute-1", `/dev/disk3s5 on /System/Volumes/Data (apfs, local, journaled, nobrowse)
/dev/disk9s1 on /Volumes/An app (1) (hfs, local, nodev, nosuid, mounted by foxcompute-1)
/dev/disk10s1 on /Volumes/An app (1)/in (hfs, local, nodev, nosuid, mounted by foxcompute-1)
/dev/disk11s1 on /Volumes/Other (hfs, local, nodev, nosuid, mounted by foxcompute-12)
//me@nas/share on /Users/me/nas (smbfs, nodev, nosuid, mounted by me)
`)
	if want := []string{"/Volumes/An app (1)/in", "/Volumes/An app (1)"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func TestBeyond(t *testing.T) {
	claims := map[int]report.Order{1: {MemoryMB: 1000, MemoryLimitMB: 2000}, 2: {MemoryMB: 3000, MemoryLimitMB: 4000}}
	for name, c := range map[string]struct {
		all  []mactop.Process
		of   int // what all claims may use
		want []int
	}{
		"within":        {[]mactop.Process{{PID: 10, UID: 1, Bytes: 1500 << 20}, {PID: 20, UID: 2, Bytes: 100 << 20}}, 5000, nil},
		"not a claim's": {[]mactop.Process{{PID: 30, UID: 501, Bytes: 9000 << 20}}, 5000, nil},
		"over its limit": {[]mactop.Process{
			{PID: 10, UID: 1, Bytes: 900 << 20}, {PID: 11, UID: 1, Bytes: 1200 << 20}, {PID: 20, UID: 2, Bytes: 2900 << 20},
		}, 9000, []int{11}},
		"over what all have": {[]mactop.Process{{PID: 10, UID: 1, Bytes: 1900 << 20}, {PID: 20, UID: 2, Bytes: 3200 << 20}}, 5000, []int{10}},
		"no limit of all":    {[]mactop.Process{{PID: 10, UID: 1, Bytes: 1900 << 20}, {PID: 20, UID: 2, Bytes: 3200 << 20}}, 0, nil},
	} {
		var got []int
		for _, p := range beyond(c.all, claims, c.of) {
			got = append(got, p.PID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestRemoveOwned(t *testing.T) {
	l, dir, outside := &launchd{}, t.TempDir(), t.TempDir()
	keep := filepath.Join(outside, "file")
	if err := errors.Join(os.WriteFile(keep, nil, 0o600), os.Symlink(outside, filepath.Join(dir, "link")), os.Mkdir(filepath.Join(dir, "sub"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := l.removeOwned(dir, os.Getuid()+1); err != nil || !exists(filepath.Join(dir, "sub")) {
		t.Error("deleted another user's", err)
	}
	if runtime.GOOS == "darwin" {
		stuck := filepath.Join(dir, "sub", "stuck")
		if err := errors.Join(os.WriteFile(stuck, nil, 0o600), exec.Command("chflags", "uchg", stuck).Run()); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.removeOwned(dir, os.Getuid()); err != nil || exists(filepath.Join(dir, "sub")) || exists(filepath.Join(dir, "link")) || !exists(keep) {
		t.Error("not only the user's own is gone", err)
	}
}

func TestJob(t *testing.T) {
	l := &launchd{cfg: Config{Dir: "/opt/a&b", RunDir: "/opt/run", SSHD: "/usr/sbin/sshd"}}
	job := l.job(3, "/opt/run/3/sshd.log")
	for _, want := range []string{"<string>network.foxden.foxcompute-claim-3</string>", "<string>/opt/a&amp;b/3/home</string>", "<string>/opt/run/3/sshd_config</string>"} {
		if !strings.Contains(job, want) {
			t.Errorf("no %s in %s", want, job)
		}
	}
	if runtime.GOOS == "darwin" {
		c := exec.Command("plutil", "-lint", "-")
		c.Stdin = strings.NewReader(job)
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
	}
	if l.start(1, report.Order{Untrusted: true}) == nil {
		t.Error("takes untrusted claims")
	}
}
