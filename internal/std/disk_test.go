package std

import (
	_ "embed"
	"math"
	"strings"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk"
)

//go:embed testdata/disk/lsblk.json
var lsblkJSON string

//go:embed testdata/disk/sfdisk.json
var sfdiskJSON string

func TestParseLsblk(t *testing.T) {
	got, err := parseLsblk(lsblkJSON, "/dev/sdb /dev/disk/by-id/wwn-1\n/dev/sdb /dev/disk/by-id/scsi-data\n\n")
	if err != nil || len(got) != 5 {
		t.Fatalf("%+v, %v", got, err)
	}
	for i, want := range []diskFacts{
		{Path: "/dev/vda", Kind: "disk", Size: 10737418240},
		{Path: "/dev/vda1", Kind: "part", Parent: "/dev/vda", Size: 10600000000, FSType: "ext4", UUID: "7d5c", Label: "root fs", Mount: "/"},
		{Path: "/dev/sdb", ByID: "/dev/disk/by-id/scsi-data", Kind: "disk", Size: 6442450944, Model: "QEMU HARDDISK", Serial: "data", FSType: "LVM2_member", UUID: "x"},
		{Path: "/dev/mapper/data-pg", Kind: "lvm", Parent: "/dev/sdb", Size: 1073741824},
		{Path: "/dev/sdc", Kind: "disk", Size: 1073741824, FSType: "LVM2_member"},
	} {
		if got[i] != want {
			t.Errorf("got  %+v\nwant %+v", got[i], want)
		}
	}
	if _, err := parseLsblk("lsblk: unknown column", ""); err == nil {
		t.Error("no JSON is no error")
	}
}

func TestSizes(t *testing.T) {
	for s, want := range map[string]int64{
		"20GiB": 20 << 30, "1MiB": 1 << 20, "3TiB": 3 << 40, "8192TiB": largest,
		"8193TiB": -1, "999999999TiB": -1, "0GiB": -1, "20GB": -1, "20": -1, "1.5GiB": -1, "-1GiB": -1, "20 GiB": -1, "rest": -1, "": -1, "1GiB\n": -1,
	} {
		n, err := parseSize(s)
		if err != nil {
			n = -1
		}
		if n != want {
			t.Errorf("%q: %d, %v, want %d", s, n, err, want)
		}
	}
	for n, want := range map[int64]string{0: "0 bytes", 1023: "1023 bytes", 1536 << 20: "1.5 GiB", 5 << 60: "5242880 TiB"} {
		if got := size(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
	for s, want := range map[string]struct {
		n    int64
		free bool
	}{"80%": {80, false}, "100%": {100, false}, "50%FREE": {20, true}, "9MiB": {3, false}, "8MiB": {2, false}, "101%": {-1, false}, "0%": {-1, false}, "5%VG": {-1, false}} {
		n, free, err := extents(s, 4*mib, 100, 40)
		if err != nil {
			n = -1
		}
		if n != want.n || free != want.free {
			t.Errorf("%s: %d, %v, %v", s, n, free, err)
		}
	}
}

func TestDiskNames(t *testing.T) {
	for p, ok := range map[string]bool{
		"/dev/sdb": true, "/dev/disk/by-id/scsi-0QEMU_x:y+z@1": true, "/dev/data/pg": true,
		"/dev": false, "/dev/": false, "/dev/../etc/passwd": false, "/dev/a//b": false, "/srv/x": false, "/dev/a b": false, "/dev/$(x)": false, "": false, "/dev/a\nb": false,
	} {
		if err := checkDevice(sdk.Path(p)); (err == nil) != ok {
			t.Errorf("%q: %v", p, err)
		}
	}
	for p, warn := range map[string]bool{"/dev/sdb": true, "/dev/vdaa1": true, "/dev/nvme0n1p2": true, "/dev/xvdb": true, "/dev/data/pg": false, "/dev/disk/by-id/x": false, "/dev/md0": false} {
		if unstable.MatchString(p) != warn {
			t.Errorf("%s: %v", p, !warn)
		}
	}
	for n, ok := range map[string]bool{"data": true, "pg_1.a+b-c": true, "-a": false, ".": false, "..": false, "a/b": false, "": false, "snapshot1": false, "pvmove0": false, "a.sidera-new": false, strings.Repeat("a", 101): false} {
		if err := checkLVM("name", n); (err == nil) != ok {
			t.Errorf("%q: %v", n, err)
		}
	}
}

func TestCheckParts(t *testing.T) {
	kind := func(s string) *string { return &s }
	for name, x := range map[string]struct {
		parts []partition
		ok    bool
	}{
		"two":           {[]partition{{Name: "a", Size: "1GiB"}, {Name: "b c", Size: "rest", Type: kind("lvm")}}, true},
		"none":          {nil, false},
		"too many":      {make([]partition, 129), false},
		"twice":         {[]partition{{Name: "a", Size: "1GiB"}, {Name: "a", Size: "1GiB"}}, false},
		"rest first":    {[]partition{{Name: "a", Size: "rest"}, {Name: "b", Size: "1GiB"}}, false},
		"a kind":        {[]partition{{Name: "a", Size: "1GiB", Type: kind("zfs")}}, false},
		"no size":       {[]partition{{Name: "a"}}, false},
		"a quote":       {[]partition{{Name: `a", size=1`, Size: "1GiB"}}, false},
		"a blank last":  {[]partition{{Name: "a ", Size: "1GiB"}}, false},
		"too long name": {[]partition{{Name: strings.Repeat("a", 37), Size: "1GiB"}}, false},
	} {
		if _, err := checkParts(x.parts); (err == nil) != x.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestParseTable(t *testing.T) {
	got, err := parseTable(sfdiskJSON)
	if err != nil || got.Label != "gpt" || len(got.Parts) != 2 || got.Parts[1].Name != "data" || got.Parts[1].Start != 2099200 {
		t.Errorf("%+v, %v", got, err)
	}
	for s, ok := range map[string]bool{
		"": true, "{}": true, "x": false,
		`{"partitiontable": {"label": "gpt", "sectorsize": 3}}`:                                        false,
		`{"partitiontable": {"label": "gpt", "partitions": [{"start": -1}]}}`:                          false,
		`{"partitiontable": {"label": "gpt", "partitions": [{"start": 1, "size": 9000000000000000}]}}`: false,
	} {
		if got, err := parseTable(s); (err == nil) != ok || got != nil {
			t.Errorf("%s: %+v, %v", s, got, err)
		}
	}
}

func TestParsePVs(t *testing.T) {
	got := parsePVs("/dev/sdb 1073741824 2147483648 data\n/dev/sdc 5 6 \nWARNING: x\n")
	if len(got) != 2 || got["/dev/sdb"] != (physical{1 << 30, 2 << 30, "data"}) || got["/dev/sdc"] != (physical{5, 6, ""}) {
		t.Errorf("%+v", got)
	}
}

// FuzzDiskReaders gives what the tools could print: a disk may come from anybody.
func FuzzDiskReaders(f *testing.F) {
	f.Add(lsblkJSON, "/dev/sdb /dev/disk/by-id/x")
	f.Add(sfdiskJSON, "/dev/sdb 1 2 data")
	f.Add(`{"partitiontable":{"sectorsize":4096,"partitions":[{"start":4398046511103,"size":4398046511103}]}}`, "")
	f.Fuzz(func(t *testing.T, text, lines string) {
		if disks, err := parseLsblk(text, lines); err == nil {
			seen := map[string]bool{}
			for _, d := range disks {
				if seen[d.Path] || d.Size < 0 {
					t.Fatalf("%+v", d)
				}
				seen[d.Path] = true
			}
		}
		if table, err := parseTable(text); err == nil && table != nil {
			for _, p := range table.Parts {
				if p.Start > math.MaxInt64/table.Sector-p.Size || (p.Start+p.Size)*table.Sector < 0 {
					t.Fatalf("%+v overflows", p)
				}
			}
		}
		for dev, pv := range parsePVs(lines) {
			if dev == "" || pv.size < 0 || pv.device < 0 {
				t.Fatalf("%q: %+v", dev, pv)
			}
		}
	})
}

// FuzzEditSwap: what is not the line of the swap stays, and a second time changes nothing.
func FuzzEditSwap(f *testing.F) {
	f.Add("# x\nUUID=1 / ext4 defaults 0 1\nUUID=2 none swap sw,pri=3 0 0", "UUID=2", true)
	f.Add("UUID=2 none swap sw 0 0\nUUID=2 none swap sw 0 0\n", "UUID=2", false)
	f.Fuzz(func(t *testing.T, old, src string, keep bool) {
		if checkSrc := (&fstabEntry{src: src, path: "none", fstype: "swap", options: "sw"}).String(); parseFstab(checkSrc) == nil || parseFstab(checkSrc).src != src {
			t.Skip()
		}
		var want *fstabEntry
		if keep {
			want = &fstabEntry{src: src, path: "none", fstype: "swap", options: "sw"}
		}
		now := editSwap(old, src, want)
		if again := editSwap(now, src, want); again != now {
			t.Fatalf("%q, then %q", now, again)
		}
		n := 0
		for line := range strings.Lines(now) {
			if e := parseFstab(line); e != nil && e.fstype == "swap" && e.src == src {
				n++
			} else if !strings.Contains(old, strings.TrimSuffix(line, "\n")) {
				t.Fatalf("%q was not there", line)
			}
		}
		if n != map[bool]int{true: 1}[keep] {
			t.Fatalf("%d lines in %q", n, now)
		}
	})
}
