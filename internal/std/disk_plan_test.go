package std_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// oneLine is a file of testdata for a canned answer: JSON without blanks.
func oneLine(t *testing.T, name string) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, []byte(testFile(name))); err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(out.String(), " ", "|")
}

func TestDiskPlans(t *testing.T) {
	b := newBench(t)
	const (
		fs    = `disk.filesystem(h, device = "/dev/data/pg", `
		fsNo  = `kind(disk.filesystem, h, device = "/dev/data/pg", `
		there = "dev=/dev/dm-0 size=2147483648 uuid=u label=old "
		vg    = `disk.volume_group(h, name = "data", devices = ["/dev/disk/by-id/a", "/dev/disk/by-id/b"])`
		vgNo  = `kind(disk.volume_group, h, name = "data", devices = ["/dev/disk/by-id/a", "/dev/disk/by-id/b"])`
		a     = "device_0=/dev/sda|2147483648 "
		bb    = "device_1=/dev/sdb|2147483648 "
		lv    = `disk.volume(h, group = "data", name = "pg", `
		lvNo  = `kind(disk.volume, h, group = "data", name = "pg", `
		of    = "group=4194304|100|40 " // 4 MiB each, 100 of them, 40 free
		parts = `disk.partitions(h, device = "/dev/disk/by-id/a", parts = [{"name": "logs", "size": "1GiB"}, {"name": "data", "size": "1GiB", "type": "lvm"}`
		pNo   = `kind(disk.partitions, h, device = "/dev/disk/by-id/a", parts = [{"name": "logs", "size": "1GiB"}`
	)
	table := "table=" + oneLine(t, "disk/sfdisk.json") + " paths=2097152|/dev/sdb1;2097152|/dev/sdb3 dev=/dev/sdb size="
	for name, x := range map[string]struct {
		script     string
		answers    []string
		expr, want string
		last       string // the last call
	}{
		"make":           {"disk_filesystem", []string{"dev=/dev/dm-0 size=99", "", "dev=/dev/dm-0 type=ext4 uuid=u"}, fs + `fstype = "ext4", label = "x").out.uuid`, `["u"]`, "look /dev/data/pg"},
		"make, not made": {"disk_filesystem", []string{"dev=/dev/dm-0 size=99", "", "dev=/dev/dm-0 reason=x"}, fsNo + `fstype = "ext4")`, `["error"]`, "look /dev/data/pg"},
		"not there":      {"disk_filesystem", []string{"", "fail=precondition"}, fsNo + `fstype = "xfs")`, `["precondition"]`, "make /dev/data/pg xfs "},
		"not empty":      {"disk_filesystem", []string{"dev=/dev/dm-0 reason=data"}, fsNo + `fstype = "ext4")`, `["precondition"]`, "look /dev/data/pg"},
		"another kind":   {"disk_filesystem", []string{there + "type=xfs"}, fsNo + `fstype = "ext4")`, `["precondition"]`, "look /dev/data/pg"},
		"the same":       {"disk_filesystem", []string{there + "type=ext4 bytes=2147483648"}, fs + `fstype = "ext4").changed`, `[False]`, "look /dev/data/pg"},
		"a little room":  {"disk_filesystem", []string{there + "type=ext4 bytes=2137483648"}, fs + `fstype = "ext4").changed`, `[False]`, "look /dev/data/pg"},
		"label":          {"disk_filesystem", []string{there + "type=ext4", ""}, fs + `fstype = "ext4", label = "new").changed`, `[True]`, "label /dev/data/pg ext4 new"},
		"label too long": {"disk_filesystem", nil, fsNo + `fstype = "xfs", label = "0123456789abc")`, `["invalid_argument"]`, ""},
		"no device":      {"disk_filesystem", nil, `kind(disk.filesystem, h, device = "/srv/x", fstype = "xfs")`, `["invalid_argument"]`, ""},
		"grow":           {"disk_filesystem", []string{there + "type=ext4 bytes=1073741824", ""}, fs + `fstype = "ext4").changed`, `[True]`, "grow /dev/data/pg ext4"},
		"do not grow":    {"disk_filesystem", []string{there + "type=ext4 bytes=1073741824"}, fs + `fstype = "ext4", grow = False).changed`, `[False]`, "look /dev/data/pg"},
		"grow xfs":       {"disk_filesystem", []string{there + "type=xfs bytes=1073741824 mounted=/x", ""}, fs + `fstype = "xfs").changed`, `[True]`, "grow /dev/data/pg xfs"},
		"xfs, unmounted": {"disk_filesystem", []string{there + "type=xfs bytes=1073741824"}, fsNo + `fstype = "xfs")`, `["precondition"]`, "look /dev/data/pg"},

		"group":              {"disk_lvm", []string{a + bb, ""}, vg + `.changed`, `[True]`, "create data /dev/disk/by-id/a /dev/disk/by-id/b"},
		"group, extended":    {"disk_lvm", []string{a + bb + "group=data|4194304|0 pvs=/dev/sda|2143289344|2147483648|data", ""}, vg + `.changed`, `[True]`, "extend data /dev/disk/by-id/b"},
		"group, grown":       {"disk_lvm", []string{a + bb + "group=data|4194304|0 pvs=/dev/sda|2143289344|2147483648|data;/dev/sdb|1069547520|2147483648|data", ""}, vg + `.changed`, `[True]`, "grow data /dev/disk/by-id/b"},
		"group, the same":    {"disk_lvm", []string{a + bb + "group=data|4194304|0 pvs=/dev/sda|2143289344|2147483648|data;/dev/sdb|2143289344|2147483648|data;/dev/sdc|1|1|data"}, vg + `.changed`, `[False]`, "group data /dev/disk/by-id/a /dev/disk/by-id/b"},
		"group, not empty":   {"disk_lvm", []string{a + bb + "reason_1=ext4"}, vgNo, `["precondition"]`, "group data /dev/disk/by-id/a /dev/disk/by-id/b"},
		"group, of another":  {"disk_lvm", []string{a + bb + "pvs=/dev/sda|1|2|other"}, vgNo, `["precondition"]`, "group data /dev/disk/by-id/a /dev/disk/by-id/b"},
		"group, a disk gone": {"disk_lvm", []string{a + bb + "group=data|4194304|1"}, vgNo, `["precondition"]`, "group data /dev/disk/by-id/a /dev/disk/by-id/b"},
		"group, twice":       {"disk_lvm", []string{a + "device_1=/dev/sda|1"}, vgNo, `["invalid_argument"]`, "group data /dev/disk/by-id/a /dev/disk/by-id/b"},
		"group, no disk yet": {"disk_lvm", []string{a + "device_1=absent", "fail=precondition"}, vgNo, `["precondition"]`, "create data /dev/disk/by-id/a /dev/disk/by-id/b"},
		"group, of nothing":  {"disk_lvm", nil, `kind(disk.volume_group, h, name = "data", devices = [])`, `["invalid_argument"]`, ""},

		"volume":              {"disk_lvm", []string{of, ""}, lv + `size = "10MiB").out.device`, `["/dev/data/pg"]`, "add data pg 3"},
		"volume, too large":   {"disk_lvm", []string{of}, lvNo + `size = "41%")`, `["precondition"]`, "volume data pg"},
		"volume, no group":    {"disk_lvm", []string{""}, lvNo + `size = "41%")`, `["precondition"]`, "volume data pg"},
		"volume, larger":      {"disk_lvm", []string{of + "volume=83886080", ""}, lv + `size = "30%").changed`, `[True]`, "enlarge data pg 30"},
		"volume, no room":     {"disk_lvm", []string{of + "volume=83886080"}, lvNo + `size = "61%")`, `["precondition"]`, "volume data pg"},
		"volume, smaller":     {"disk_lvm", []string{of + "volume=83886080"}, lvNo + `size = "19%")`, `["precondition"]`, "volume data pg"},
		"volume, the same":    {"disk_lvm", []string{of + "volume=83886080"}, lv + `size = "80MiB").changed`, `[False]`, "volume data pg"},
		"volume, of the free": {"disk_lvm", []string{of + "volume=83886080"}, lv + `size = "100%FREE").changed`, `[False]`, "volume data pg"},
		"volume, cut off":     {"disk_lvm", []string{of + "unfinished=83886080", ""}, lv + `size = "20%").changed`, `[True]`, "finish data pg"},
		"volume, no size":     {"disk_lvm", nil, lvNo + `size = "20")`, `["invalid_argument"]`, ""},

		"partitions":                 {"disk_partitions", []string{"dev=/dev/sdb size=6442450944", "", table + "6442450944"}, parts + `]).out.devices`, `[{"data": "/dev/sdb3", "logs": "/dev/sdb1"}]`, "look /dev/disk/by-id/a"},
		"partitions, the same":       {"disk_partitions", []string{table + "6442450944"}, parts + `]).changed`, `[False]`, "look /dev/disk/by-id/a"},
		"partitions, one more":       {"disk_partitions", []string{table + "6442450944", "fail=error"}, strings.Replace(parts, "disk.partitions(", "kind(disk.partitions, ", 1) + `, {"name": "x", "size": "rest"}])`, `["error"]`, "append /dev/disk/by-id/a"},
		"partitions, no room":        {"disk_partitions", []string{table + "2247483648"}, strings.Replace(parts, "disk.partitions(", "kind(disk.partitions, ", 1) + `, {"name": "x", "size": "1GiB"}])`, `["precondition"]`, "look /dev/disk/by-id/a"},
		"partitions, grown":          {"disk_partitions", []string{table + "6442450944", "fail=error"}, strings.Replace(parts, "disk.partitions(", "kind(disk.partitions, ", 1) + `], grow = True)`, `["error"]`, "grow /dev/disk/by-id/a 3"},
		"partitions, one less":       {"disk_partitions", []string{table + "6442450944"}, pNo + `])`, `["precondition"]`, "look /dev/disk/by-id/a"},
		"partitions, renamed":        {"disk_partitions", []string{table + "6442450944"}, pNo + `, {"name": "x", "size": "1GiB"}])`, `["precondition"]`, "look /dev/disk/by-id/a"},
		"partitions, of a kind":      {"disk_partitions", []string{table + "6442450944"}, pNo + `, {"name": "data", "size": "1GiB", "type": "swap"}])`, `["precondition"]`, "look /dev/disk/by-id/a"},
		"partitions, larger":         {"disk_partitions", []string{table + "6442450944"}, pNo + `, {"name": "data", "size": "2GiB"}])`, `["precondition"]`, "look /dev/disk/by-id/a"},
		"partitions, too large":      {"disk_partitions", []string{table + "6442450944"}, pNo + `, {"name": "data", "size": "9GiB"}], grow = True)`, `["precondition"]`, "look /dev/disk/by-id/a"},
		"partitions, cut off":        {"disk_partitions", []string{strings.Replace(table, ";2097152", ";7", 1) + "6442450944", "", table + "6442450944"}, parts + `]).changed`, `[True]`, "look /dev/disk/by-id/a"},
		"partitions, not read":       {"disk_partitions", []string{strings.Replace(table, ";2097152", ";7", 1) + "6442450944"}, strings.Replace(parts, "disk.partitions(", "kind(disk.partitions, ", 1) + `])`, `["error"]`, "look /dev/disk/by-id/a"},
		"partitions, not empty":      {"disk_partitions", []string{"dev=/dev/sdb reason=x"}, pNo + `])`, `["precondition"]`, "look /dev/disk/by-id/a"},
		"partitions, of DOS":         {"disk_partitions", []string{`dev=/dev/sdb table={"partitiontable":{"label":"dos"}}`}, pNo + `])`, `["unsupported"]`, "look /dev/disk/by-id/a"},
		"partitions, an empty table": {"disk_partitions", []string{`dev=/dev/sdb size=6442450944 table={"partitiontable":{"label":"gpt"}} reason=x`, "fail=error"}, pNo + `])`, `["error"]`, "append /dev/disk/by-id/a"},

		"list": {"disk_list", []string{"lsblk=" + oneLine(t, "disk/lsblk.json") + " reasons=/dev/sdb|;/dev/sdc|it|is|read|only"},
			`[(d.path, d.empty, d.reason) for d in disk.list(h).out.disks if d.kind == "disk"]`, `[[("/dev/vda", False, "it is a disk"), ("/dev/sdb", True, ""), ("/dev/sdc", False, "it is read only")]]`, ""},

		"swap":          {"swap", []string{"uid=0", ""}, `system.mount(h, path = "none", src = "UUID=u", fstype = "swap").changed`, `[True]`, "reload UUID=u"},
		"swap, off":     {"swap", []string{"uid=0 on=1", ""}, `system.mount(h, path = "none", src = "UUID=u", fstype = "swap", state = "absent").changed`, `[True]`, "off UUID=u "},
		"swap, not on":  {"swap", []string{"uid=0", "fail=error"}, `kind(system.mount, h, path = "none", src = "UUID=u", fstype = "swap")`, `["error"]`, "on UUID=u "},
		"swap, user":    {"swap", []string{"uid=7"}, `kind(system.mount, h, path = "none", src = "UUID=u", fstype = "swap")`, `["permission"]`, "look UUID=u"},
		"swap, no src":  {"swap", nil, `kind(system.mount, h, path = "none", fstype = "swap", state = "absent")`, `["invalid_argument"]`, ""},
		"swap, a place": {"swap", nil, `kind(system.mount, h, path = "/srv/x", src = "UUID=u", fstype = "swap")`, `["invalid_argument"]`, ""},
	} {
		got, c := b.calls(map[string][]string{x.script: x.answers}, x.expr)
		if last := strings.Join(c.args[x.script], " "); got != x.want || last != x.last {
			t.Errorf("%s: %s, last %q", name, got, last)
		}
	}
	_, c := b.calls(map[string][]string{"disk_partitions": {"dev=/dev/sdb size=6442450944", "fail=error"}}, strings.Replace(parts, "disk.partitions(", "kind(disk.partitions, ", 1)+`])`)
	want := "label: gpt\nname=\"logs\", type=0FC63DAF-8483-4772-8E79-3D69D8477DE4, size=1024MiB\nname=\"data\", type=E6D6D379-F507-44C2-A23C-238F2A3DF928, size=1024MiB\n"
	if got := c.stdin["disk_partitions"]; got != want {
		t.Errorf("%q", got)
	}
}
