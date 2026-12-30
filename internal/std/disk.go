package std

import (
	"encoding/json"
	"fmt"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

// The operations of disk (.specs/sidera-disks.md). None of them erases data: what
// they write to is shown to be empty by sh/disk.sh, once for the plan and once more,
// under a lock, right before the change. There is no way to tell them not to look.

// diskOps are the operations on disks, volumes and file systems.
func diskOps() []sdk.Operation {
	return []sdk.Operation{
		sdk.TargetOp[none, diskListOut]{Name: "list", Doc: doc("disk.list"), Effect: sdk.Reads, Check: diskList},
		planned("partitions", doc("disk.partitions"), diskPartitions),
		planned("volume_group", doc("disk.volume_group"), diskVolumeGroup),
		planned("volume", doc("disk.volume"), diskVolume),
		planned("filesystem", doc("disk.filesystem"), diskFilesystem),
	}
}

const mib = 1 << 20

// slack is how much larger than what is on it a device may be, before anything
// grows: file systems, physical volumes and tables all leave some room at the end.
const slack = 16 * mib

// disk runs an action of one of the scriptlets that share sh/disk.sh.
func disk(ctx sdk.Ctx, h sdk.Host, name, stdin string, args ...string) (*sdk.Output, error) {
	s := sdk.Script{Name: name, Text: text("disk", name), Args: args}
	if stdin != "" {
		s.Stdin = []byte(stdin)
	}
	return do(ctx, h, s)
}

var devicePattern = regexp.MustCompile(`^/dev/[A-Za-z0-9_.:+=@,/-]+$`)

// checkDevice refuses what is no path of a device, before it gets to a tool.
func checkDevice(p sdk.Path) error {
	if s := string(p); !devicePattern.MatchString(s) || path.Clean(s) != s {
		return invalid("device %q: it must be a path below /dev, such as /dev/disk/by-id/virtio-data", s)
	}
	return nil
}

// unstable are the names that the kernel gives to disks as it finds them.
var unstable = regexp.MustCompile(`^/dev/((s|v|xv|h)d[a-z]+|nvme[0-9]+n[0-9]+)(p?[0-9]+)?$`)

// named warns about a name that may be another disk's after a restart.
func named(ctx sdk.Ctx, p sdk.Path) {
	if unstable.MatchString(string(p)) {
		ctx.Warn("another disk may have this name after a restart: use one in /dev/disk/by-id", "device", string(p))
	}
}

// who describes the device that was found, for the diff: a person compares it with
// the one that was meant.
func who(given sdk.Path, dev, bytes, model, serial string) string {
	s := string(given)
	if dev != s {
		s += " (" + dev + ")"
	}
	s += ", " + size(amount(bytes))
	if model = strings.TrimSpace(model); model != "" {
		s += ", " + model
	}
	if serial = strings.TrimSpace(serial); serial != "" {
		s += ", serial " + serial
	}
	return s
}

// amount reads a number that a tool printed; 0 if it is none.
func amount(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// size is a number of bytes for people.
func size(n int64) string {
	units := []string{"bytes", "KiB", "MiB", "GiB", "TiB"}
	f, i := float64(n), 0
	for f >= 1024 && i < len(units)-1 {
		f, i = f/1024, i+1
	}
	return strconv.FormatFloat(math.Round(f*10)/10, 'f', -1, 64) + " " + units[i]
}

// largest is more than any disk has, and few enough bytes that sums of them fit.
const largest = 1 << 53

var sizePattern = regexp.MustCompile(`^([1-9][0-9]{0,8})(MiB|GiB|TiB)$`)

// parseSize reads an amount such as "20GiB".
func parseSize(s string) (int64, error) {
	m := sizePattern.FindStringSubmatch(s)
	if m == nil {
		return 0, invalid("size %q: want a whole number with MiB, GiB or TiB, such as \"20GiB\"", s)
	}
	n, unit := amount(m[1]), map[string]int64{"MiB": mib, "GiB": mib << 10, "TiB": mib << 20}[m[2]]
	if n > largest/unit {
		return 0, invalid("size %q: more than %s", s, size(largest))
	}
	return n * unit, nil
}

type diskListOut struct {
	Disks []diskFacts `sidera:"disks" doc:"the block devices: path, by_id, kind (disk, part, lvm...), parent, size in bytes, model, serial, fstype, uuid, label, mount, empty, and reason, why it is not empty"`
}

type diskFacts struct {
	Path   string `sidera:"path"`
	ByID   string `sidera:"by_id"`
	Kind   string `sidera:"kind"`
	Parent string `sidera:"parent"`
	Size   int64  `sidera:"size"`
	Model  string `sidera:"model"`
	Serial string `sidera:"serial"`
	FSType string `sidera:"fstype"`
	UUID   string `sidera:"uuid"`
	Label  string `sidera:"label"`
	Mount  string `sidera:"mount"`
	Empty  bool   `sidera:"empty"`
	Reason string `sidera:"reason"`
}

// lsblkDevice is a device in the JSON of lsblk, whose older versions give numbers as
// strings.
type lsblkDevice struct {
	Name       string        `json:"name"`
	Path       string        `json:"path"`
	Parent     string        `json:"pkname"`
	Type       string        `json:"type"`
	Size       json.Number   `json:"size"`
	Model      string        `json:"model"`
	Serial     string        `json:"serial"`
	FSType     string        `json:"fstype"`
	UUID       string        `json:"uuid"`
	Label      string        `json:"label"`
	MountPoint string        `json:"mountpoint"`
	Children   []lsblkDevice `json:"children"`
}

// parseLsblk reads the devices that lsblk lists, each once, though one below several
// others comes several times. links has "DEVICE LINK" lines.
func parseLsblk(text, links string) ([]diskFacts, error) {
	var in struct {
		Devices []lsblkDevice `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(text), &in); err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	ids := map[string]string{}
	for l := range strings.Lines(links) {
		if dev, link, ok := strings.Cut(strings.TrimSpace(l), " "); ok && (ids[dev] == "" || link < ids[dev]) {
			ids[dev] = link
		}
	}
	out, seen := []diskFacts{}, map[string]bool{}
	var walk func(devices []lsblkDevice, parent string)
	walk = func(devices []lsblkDevice, parent string) {
		for _, d := range devices {
			at := d.Path
			if at == "" {
				at = "/dev/" + d.Name
			}
			if !seen[at] {
				seen[at] = true
				out = append(out, diskFacts{
					Path: at, ByID: ids[at], Kind: d.Type, Parent: parent, Size: amount(d.Size.String()), Model: strings.TrimSpace(d.Model),
					Serial: d.Serial, FSType: d.FSType, UUID: d.UUID, Label: d.Label, Mount: d.MountPoint,
				})
			}
			walk(d.Children, at)
		}
	}
	walk(in.Devices, "")
	return out, nil
}

// diskList is disk.list.
func diskList(ctx sdk.Ctx, h sdk.Host, _ none) (p sdk.Plan[diskListOut], err error) {
	o, err := disk(ctx, h, "disk_list", "")
	if err != nil {
		return p, err
	}
	if p.Out.Disks, err = parseLsblk(o.Get("lsblk"), o.Get("links")); err != nil {
		return p, err
	}
	reasons := map[string]string{}
	for l := range strings.Lines(o.Get("reasons")) {
		at, reason, _ := strings.Cut(strings.TrimSuffix(l, "\n"), " ")
		reasons[at] = reason
	}
	for i := range p.Out.Disks {
		d := &p.Out.Disks[i]
		reason, looked := reasons[d.Path]
		if d.Reason, d.Empty = reason, looked && reason == ""; !looked {
			d.Reason = "it is a " + d.Kind
		}
	}
	return p, nil
}

type filesystemIn struct {
	Device sdk.Path `sidera:"device,required" doc:"the device, best by a name that stays, such as /dev/disk/by-id/... or /dev/GROUP/VOLUME"`
	FSType string   `sidera:"fstype,required,enum=ext4|xfs|swap" doc:"the kind of file system; swap is space to swap to"`
	Label  string   `sidera:"label" doc:"its label (default: none, and one that is there stays)"`
	Grow   bool     `sidera:"grow,default=true" doc:"make it larger when its device has grown; xfs has to be mounted for that"`
}

type filesystemOut struct {
	Device string `sidera:"device" doc:"the device, as it was given"`
	UUID   string `sidera:"uuid,known_after_apply" doc:"the UUID of the file system, for the src of system.mount"`
}

// labelLimits are the bytes that a label can have.
var labelLimits = map[string]int{"ext4": 16, "xfs": 12, "swap": 15}

var labelPattern = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*$`)

// diskFilesystem is disk.filesystem.
func diskFilesystem(ctx sdk.Ctx, h sdk.Host, in filesystemIn) (p sdk.Plan[filesystemOut], _ func(*filesystemOut) error, err error) {
	if err := checkDevice(in.Device); err != nil {
		return p, nil, err
	}
	if in.Label != "" && (!labelPattern.MatchString(in.Label) || len(in.Label) > labelLimits[in.FSType]) {
		return p, nil, invalid("label %q: for %s it has at most %d letters, digits, _, . and -", in.Label, in.FSType, labelLimits[in.FSType])
	}
	named(ctx, in.Device)
	p.Out.Device = string(in.Device)
	run := func(action string, args ...string) (*sdk.Output, error) {
		return disk(ctx, h, "disk_filesystem", "", append([]string{action, string(in.Device)}, args...)...)
	}
	o, err := run("look")
	if err != nil {
		return p, nil, err
	}
	var steps [][]string
	switch dev, kind := o.Get("dev"), o.Get("type"); {
	case dev == "":
		// what makes the device may come before this in the same course: a
		// simulation goes on, and a run fails when it gets there
		p.Diff = fmt.Sprintf("%s: %s, once the device is there\n", in.Device, in.FSType)
		steps = append(steps, []string{"make", in.FSType, in.Label})
	case kind == "" && o.Get("reason") != "":
		return p, nil, sdk.Errorf("precondition", "%s is not empty: %s", in.Device, o.Get("reason"))
	case kind == "":
		p.Diff = fmt.Sprintf("%s: a new %s\n", who(in.Device, o.Get("dev"), o.Get("size"), o.Get("model"), o.Get("serial")), in.FSType)
		steps = append(steps, []string{"make", in.FSType, in.Label})
	case kind != in.FSType:
		return p, nil, sdk.Errorf("precondition", "%s is not empty: there is %s on it, not %s", in.Device, kind, in.FSType)
	default:
		p.Out.UUID = o.Get("uuid")
		if in.Label != "" && in.Label != o.Get("label") {
			p.Diff += fmt.Sprintf("%s: label %q, was %q\n", in.Device, in.Label, o.Get("label"))
			steps = append(steps, []string{"label", in.FSType, in.Label})
		}
		if have, all := amount(o.Get("bytes")), amount(o.Get("size")); in.Grow && have > 0 && all-have > slack {
			if in.FSType == "xfs" && o.Get("mounted") == "" {
				return p, nil, sdk.Errorf("precondition", "%s has grown to %s, and its xfs of %s grows only while it is mounted: mount it first, or pass grow = False", in.Device, size(all), size(have))
			}
			p.Diff += fmt.Sprintf("%s: %s, was %s\n", in.Device, size(all), size(have))
			steps = append(steps, []string{"grow", in.FSType})
		}
	}
	p.Changed = len(steps) > 0
	return p, func(out *filesystemOut) error {
		for _, s := range steps {
			if _, err := run(s[0], s[1:]...); err != nil {
				return err
			}
		}
		if out.UUID != "" {
			return nil
		}
		o, err := run("look")
		if err != nil {
			return err
		}
		if out.UUID = o.Get("uuid"); o.Get("type") != in.FSType || out.UUID == "" {
			return sdk.Errorf("error", "%s: the new %s is not there: %s", in.Device, in.FSType, o.Get("reason"))
		}
		return nil
	}, nil
}

type volumeGroupIn struct {
	Name    string     `sidera:"name,required" doc:"the name of the volume group"`
	Devices []sdk.Path `sidera:"devices,required" doc:"its disks or partitions, best by names that stay, such as /dev/disk/by-id/..."`
}

type volumeGroupOut struct {
	Name string `sidera:"name" doc:"the name of the volume group"`
}

// lvmName is a name that LVM takes, and that is a directory in /dev which nothing
// else has.
var lvmName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,99}$`)

// checkLVM refuses what is no name for a group or a volume.
func checkLVM(what, name string) error {
	if !lvmName.MatchString(name) || strings.HasPrefix(name, "snapshot") || strings.HasPrefix(name, "pvmove") || strings.HasSuffix(name, ".sidera-new") {
		return invalid("%s %q: want letters, digits, _, ., + and -, and no name that LVM or sidera keeps for itself", what, name)
	}
	return nil
}

// physical is a physical volume, as pvs has it.
type physical struct {
	size, device int64  // of the volume, and of the device that it is on
	group        string // empty: none
}

// parsePVs reads the lines "DEVICE SIZE DEVICE_SIZE [GROUP]".
func parsePVs(s string) map[string]physical {
	out := map[string]physical{}
	for l := range strings.Lines(s) {
		w := strings.Fields(l)
		if len(w) < 3 {
			continue
		}
		pv := physical{size: amount(w[1]), device: amount(w[2])}
		if len(w) > 3 {
			pv.group = w[3]
		}
		out[w[0]] = pv
	}
	return out
}

// diskVolumeGroup is disk.volume_group.
func diskVolumeGroup(ctx sdk.Ctx, h sdk.Host, in volumeGroupIn) (p sdk.Plan[volumeGroupOut], _ func(*volumeGroupOut) error, err error) {
	if err := checkLVM("name", in.Name); err != nil {
		return p, nil, err
	}
	if len(in.Devices) == 0 {
		return p, nil, invalid("devices: a volume group needs one at least")
	}
	devices := make([]string, len(in.Devices))
	for i, d := range in.Devices {
		if err := checkDevice(d); err != nil {
			return p, nil, err
		}
		named(ctx, d)
		devices[i] = string(d)
	}
	p.Out.Name = in.Name
	run := func(action string, args ...string) (*sdk.Output, error) {
		return disk(ctx, h, "disk_lvm", "", append([]string{action, in.Name}, args...)...)
	}
	o, err := run("group", devices...)
	if err != nil {
		return p, nil, err
	}
	group := strings.Fields(o.Get("group"))
	if len(group) == 3 && group[2] != "0" {
		return p, nil, sdk.Errorf("precondition", "the volume group %s lacks %s of its devices: look at it with pvs", in.Name, group[2])
	}
	pvs := parsePVs(o.Get("pvs"))
	var add, grow []string
	seen := map[string]string{}
	for i, d := range devices {
		dev, bytes, _ := strings.Cut(o.Get("device_"+strconv.Itoa(i)), " ")
		if first, twice := seen[dev]; twice && dev != "absent" {
			return p, nil, invalid("devices: %s and %s are the same device", first, d)
		}
		seen[dev] = d
		pv, is := pvs[dev]
		switch {
		case dev == "absent":
			p.Diff += fmt.Sprintf("%s: %s, once the device is there\n", in.Name, d)
			add = append(add, d)
		case is && pv.group == in.Name && len(group) > 0:
			if pv.device-pv.size > max(slack, 2*amount(group[1])) {
				p.Diff += fmt.Sprintf("%s: %s: %s, was %s\n", in.Name, d, size(pv.device), size(pv.size))
				grow = append(grow, d)
			}
		case is && pv.group != "":
			return p, nil, sdk.Errorf("precondition", "%s belongs to the volume group %s", d, pv.group)
		case o.Get("reason_"+strconv.Itoa(i)) != "":
			return p, nil, sdk.Errorf("precondition", "%s is not empty: %s", d, o.Get("reason_"+strconv.Itoa(i)))
		default:
			p.Diff += fmt.Sprintf("%s: + %s\n", in.Name, who(in.Devices[i], dev, bytes, "", ""))
			add = append(add, d)
		}
	}
	for dev, pv := range pvs {
		if _, listed := seen[dev]; pv.group == in.Name && !listed {
			ctx.Warn("the volume group has a device that the course does not list; it stays", "group", in.Name, "device", dev)
		}
	}
	p.Changed = len(add)+len(grow) > 0
	return p, func(*volumeGroupOut) error {
		if len(add) > 0 {
			action := "extend"
			if len(group) == 0 {
				action = "create"
			}
			if _, err := run(action, add...); err != nil {
				return err
			}
		}
		if len(grow) > 0 {
			_, err := run("grow", grow...)
			return err
		}
		return nil
	}, nil
}

type volumeIn struct {
	Group string `sidera:"group,required" doc:"its volume group"`
	Name  string `sidera:"name,required" doc:"the name of the volume"`
	Size  string `sidera:"size,required" doc:"an amount, such as \"20GiB\"; a share of the group, such as \"80%\"; or of what is free when the volume is made, such as \"100%FREE\""`
}

type volumeOut struct {
	Device string `sidera:"device" doc:"its path, /dev/GROUP/NAME"`
}

var sharePattern = regexp.MustCompile(`^([1-9][0-9]?|100)%(FREE)?$`)

// extents is a size in the extents of a group; free says that it is a share of what is
// free, which means nothing for a volume that is there.
func extents(s string, extent, all, free int64) (n int64, ofFree bool, err error) {
	if m := sharePattern.FindStringSubmatch(s); m != nil {
		if m[2] != "" {
			return free * amount(m[1]) / 100, true, nil
		}
		return all * amount(m[1]) / 100, false, nil
	}
	bytes, err := parseSize(s)
	if err != nil || extent == 0 {
		return 0, false, err
	}
	return (bytes + extent - 1) / extent, false, nil
}

// diskVolume is disk.volume.
func diskVolume(ctx sdk.Ctx, h sdk.Host, in volumeIn) (p sdk.Plan[volumeOut], _ func(*volumeOut) error, err error) {
	if err := checkLVM("group", in.Group); err != nil {
		return p, nil, err
	}
	if err := checkLVM("name", in.Name); err != nil {
		return p, nil, err
	}
	if _, _, err := extents(in.Size, 0, 0, 0); err != nil {
		return p, nil, err
	}
	p.Out.Device = "/dev/" + in.Group + "/" + in.Name
	run := func(action string, args ...string) (*sdk.Output, error) {
		return disk(ctx, h, "disk_lvm", "", append([]string{action, in.Group}, args...)...)
	}
	o, err := run("volume", in.Name)
	if err != nil {
		return p, nil, err
	}
	group, volume := strings.Fields(o.Get("group")), strings.Fields(o.Get("volume"))
	if len(group) != 3 {
		// disk.volume_group may come before this in the same course
		p.Changed, p.Diff = true, fmt.Sprintf("%s: %s, once the volume group is there\n", p.Out.Device, in.Size)
		return p, func(*volumeOut) error {
			return sdk.Errorf("precondition", "there is no volume group %s: disk.volume_group makes it", in.Group)
		}, nil
	}
	extent, free := amount(group[0]), amount(group[2])
	if extent == 0 {
		return p, nil, sdk.Errorf("error", "vgs does not say how large the extents of %s are", in.Group)
	}
	want, ofFree, err := extents(in.Size, extent, amount(group[1]), free)
	if err != nil {
		return p, nil, err
	}
	var steps [][]string
	unfinished := strings.Fields(o.Get("unfinished"))
	if len(volume) == 0 && len(unfinished) == 0 {
		if want == 0 || want > free {
			return p, nil, sdk.Errorf("precondition", "%s: %s is %s, and %s has %s free", p.Out.Device, in.Size, size(want*extent), in.Group, size(free*extent))
		}
		p.Diff = fmt.Sprintf("%s: a new volume, %s\n", p.Out.Device, size(want*extent))
		steps = append(steps, []string{"add", in.Name, strconv.FormatInt(want, 10)})
	} else {
		if len(volume) == 0 {
			p.Diff += p.Out.Device + ": a new volume, which a run that was cut off had begun\n"
			steps = append(steps, []string{"finish", in.Name})
			volume = unfinished
		}
		have := amount(volume[0]) / extent
		switch {
		case ofFree || want == have:
		case want < have:
			return p, nil, sdk.Errorf("precondition", "%s has %s, and %s is less: making it smaller could cut off data, so sidera does not", p.Out.Device, size(have*extent), in.Size)
		case want-have > free:
			return p, nil, sdk.Errorf("precondition", "%s: %s is %s more than now, and %s has %s free", p.Out.Device, in.Size, size((want-have)*extent), in.Group, size(free*extent))
		default:
			p.Diff += fmt.Sprintf("%s: %s, was %s\n", p.Out.Device, size(want*extent), size(have*extent))
			steps = append(steps, []string{"enlarge", in.Name, strconv.FormatInt(want, 10)})
		}
	}
	p.Changed = len(steps) > 0
	return p, func(*volumeOut) error {
		for _, s := range steps {
			if _, err := run(s[0], s[1:]...); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

type partitionsIn struct {
	Device sdk.Path    `sidera:"device,required" doc:"the disk, best by a name that stays, such as /dev/disk/by-id/..."`
	Parts  []partition `sidera:"parts,required" doc:"all its partitions in order, each with a name, a size such as \"20GiB\" or, for the last one, \"rest\", and a type: linux, lvm, swap, esp or bios (default: linux)"`
	Grow   bool        `sidera:"grow" doc:"make the last partition larger when the disk has grown"`
}

type partition struct {
	Name string  `sidera:"name,required"`
	Size string  `sidera:"size,required"`
	Type *string `sidera:"type"`
}

type partitionsOut struct {
	Devices map[string]string `sidera:"devices,known_after_apply" doc:"the path of each partition, by its name"`
}

// partitionTypes are the kinds of partitions of a GPT.
var partitionTypes = map[string]string{
	"linux": "0FC63DAF-8483-4772-8E79-3D69D8477DE4",
	"lvm":   "E6D6D379-F507-44C2-A23C-238F2A3DF928",
	"swap":  "0657FD6D-A4AB-43C4-84E5-0933C84B4F4F",
	"esp":   "C12A7328-F81F-11D2-BA4B-00A0C93EC93B",
	"bios":  "21686148-6449-6E6F-744E-656564454649",
}

var partitionName = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_. -]{0,35}$`)

// trailing is the number of a partition in its path.
var trailing = regexp.MustCompile(`[0-9]+$`)

// table is a partition table, as sfdisk has it. Its numbers are of sectors.
type table struct {
	Label  string `json:"label"`
	Sector int64  `json:"sectorsize"`
	Parts  []struct {
		Node  string `json:"node"`
		Start int64  `json:"start"`
		Size  int64  `json:"size"`
		Type  string `json:"type"`
		Name  string `json:"name"`
	} `json:"partitions"`
}

// parseTable reads the JSON of sfdisk; nil if there is no table.
func parseTable(s string) (*table, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var in struct {
		Table *table `json:"partitiontable"`
	}
	if err := json.Unmarshal([]byte(s), &in); err != nil {
		return nil, fmt.Errorf("sfdisk: %w", err)
	}
	if in.Table == nil {
		return nil, nil
	}
	if in.Table.Sector == 0 {
		in.Table.Sector = 512 // what older versions do not say
	}
	if s := in.Table.Sector; s < 512 || s > mib || s&(s-1) != 0 {
		return nil, fmt.Errorf("sfdisk: sectors of %d bytes", s)
	}
	for i, p := range in.Table.Parts {
		if p.Start < 0 || p.Size < 0 || p.Start > math.MaxInt64/mib/2 || p.Size > math.MaxInt64/mib/2 {
			return nil, fmt.Errorf("sfdisk: partition %d is out of range", i+1)
		}
	}
	return in.Table, nil
}

// checkParts refuses a list that cannot be a table, and gives the sizes; 0 is the rest.
func checkParts(parts []partition) ([]int64, error) {
	if len(parts) == 0 || len(parts) > 128 {
		return nil, invalid("parts: want 1 to 128 partitions")
	}
	sizes, seen := make([]int64, len(parts)), map[string]bool{}
	for i, p := range parts {
		switch {
		case !partitionName.MatchString(p.Name) || strings.HasSuffix(p.Name, " "):
			return nil, invalid("parts: name %q: want up to 36 letters, digits, blanks, _, . and -", p.Name)
		case seen[p.Name]:
			return nil, invalid("parts: two have the name %q", p.Name)
		case p.Type != nil && partitionTypes[*p.Type] == "":
			return nil, invalid("parts: type %q: want linux, lvm, swap, esp or bios", *p.Type)
		}
		seen[p.Name] = true
		if p.Size == "rest" {
			if i != len(parts)-1 {
				return nil, invalid("parts: only the last one can have the rest")
			}
			continue
		}
		var err error
		if sizes[i], err = parseSize(p.Size); err != nil {
			return nil, err
		}
	}
	return sizes, nil
}

// diskPartitions is disk.partitions.
func diskPartitions(ctx sdk.Ctx, h sdk.Host, in partitionsIn) (p sdk.Plan[partitionsOut], _ func(*partitionsOut) error, err error) {
	if err := checkDevice(in.Device); err != nil {
		return p, nil, err
	}
	sizes, err := checkParts(in.Parts)
	if err != nil {
		return p, nil, err
	}
	named(ctx, in.Device)
	run := func(stdin, action string, args ...string) (*sdk.Output, error) {
		return disk(ctx, h, "disk_partitions", stdin, append([]string{action, string(in.Device)}, args...)...)
	}
	o, err := run("", "look")
	if err != nil {
		return p, nil, err
	}
	have, err := parseTable(o.Get("table"))
	if err != nil {
		return p, nil, err
	}
	if have == nil && o.Get("reason") != "" {
		return p, nil, sdk.Errorf("precondition", "%s is not empty: %s", in.Device, o.Get("reason"))
	}
	action := "append"
	if have == nil {
		have, action = &table{Label: "gpt", Sector: 512}, "make"
	} else if have.Label != "gpt" {
		return p, nil, sdk.Errorf("unsupported", "%s has a partition table of the kind %s, not gpt", in.Device, have.Label)
	}
	if len(have.Parts) > len(in.Parts) {
		return p, nil, sdk.Errorf("precondition", "%s has %d partitions, and parts lists %d: list all of them, as none is removed", in.Device, len(have.Parts), len(in.Parts))
	}
	end, grow := int64(mib), false
	for i, q := range have.Parts {
		want := in.Parts[i]
		start, bytes := q.Start*have.Sector, q.Size*have.Sector
		switch {
		case q.Name != want.Name:
			return p, nil, sdk.Errorf("precondition", "partition %d of %s has the name %q, not %q: those that are there come first, in their order", i+1, in.Device, q.Name, want.Name)
		case want.Type != nil && !strings.EqualFold(q.Type, partitionTypes[*want.Type]):
			return p, nil, sdk.Errorf("precondition", "partition %q of %s has the type %s, not %s", q.Name, in.Device, q.Type, *want.Type)
		case bytes < sizes[i] && (!in.Grow || i != len(in.Parts)-1):
			return p, nil, sdk.Errorf("precondition", "partition %q of %s has %s, not %s: only the last one can grow, with grow = True", q.Name, in.Device, size(bytes), want.Size)
		}
		end = max(end, start+bytes)
	}
	// the copy of the table at the end takes less than 1 MiB
	disk := amount(o.Get("size"))
	left := (disk-mib)/mib*mib - end
	name := "the disk"
	if o.Get("dev") != "" {
		name = who(in.Device, o.Get("dev"), o.Get("size"), o.Get("model"), o.Get("serial"))
	}
	last := len(in.Parts) - 1
	number := "" // of the last partition: there may be gaps
	if n := len(have.Parts); n == len(in.Parts) && in.Grow {
		q := have.Parts[last]
		number = trailing.FindString(q.Node)
		if q.Size*have.Sector+max(left, 0) < sizes[last] {
			return p, nil, sdk.Errorf("precondition", "partition %q of %s has %s, and %s behind it is free: not enough for %s", q.Name, in.Device, size(q.Size*have.Sector), size(max(left, 0)), in.Parts[last].Size)
		}
		grow = left > slack || q.Size*have.Sector < sizes[last]
		if grow && (q.Start+q.Size)*have.Sector != end {
			return p, nil, sdk.Errorf("precondition", "partition %q of %s is not the last one on the disk, so it cannot grow", q.Name, in.Device)
		}
	}
	if grow {
		p.Diff = fmt.Sprintf("%s: partition %q larger by %s\n", name, in.Parts[last].Name, size(left))
	}
	var lines strings.Builder
	if action == "make" {
		lines.WriteString("label: gpt\n")
	}
	for i := len(have.Parts); i < len(in.Parts); i++ {
		q, kind := in.Parts[i], "linux"
		if q.Type != nil {
			kind = *q.Type
		}
		fmt.Fprintf(&lines, "name=%q, type=%s", q.Name, partitionTypes[kind])
		if sizes[i] > 0 {
			fmt.Fprintf(&lines, ", size=%dMiB", sizes[i]/mib)
		}
		lines.WriteByte('\n')
		// aligned to the next MiB
		left -= max(sizes[i], mib) + mib
		p.Diff += fmt.Sprintf("%s: + partition %q, %s, %s\n", name, q.Name, kind, q.Size)
	}
	fresh := len(in.Parts) > len(have.Parts)
	switch {
	case o.Get("dev") == "":
		p.Diff = fmt.Sprintf("%s: %d partitions, once the device is there\n", in.Device, len(in.Parts))
	case fresh && left < -mib:
		return p, nil, sdk.Errorf("precondition", "the partitions do not fit on %s, which has %s", in.Device, size(disk))
	}
	p.Out.Devices = paths(in.Parts, have, o)
	if !fresh && !grow && len(p.Out.Devices) != len(in.Parts) {
		action = "read"
		p.Diff = fmt.Sprintf("%s: the kernel reads the partitions again, as it has others\n", name)
	}
	p.Changed = p.Diff != ""
	return p, func(out *partitionsOut) error {
		var err error
		if grow {
			_, err = run("", "grow", number)
		} else {
			_, err = run(lines.String(), action)
		}
		if err != nil {
			return err
		}
		o, err := run("", "look")
		if err != nil {
			return err
		}
		if have, err = parseTable(o.Get("table")); err != nil {
			return err
		}
		if out.Devices = paths(in.Parts, have, o); len(out.Devices) != len(in.Parts) {
			return sdk.Errorf("error", "%s: the kernel has %d of the partitions, not %d: restart the host", in.Device, len(out.Devices), len(in.Parts))
		}
		return nil
	}, nil
}

// paths are the devices of the partitions, by name, of which the kernel knows the size
// that the table has. It tells them in lines "SIZE PATH", with sizes in 512 bytes.
func paths(parts []partition, have *table, o *sdk.Output) map[string]string {
	out := map[string]string{}
	if have == nil {
		return out
	}
	for l := range strings.Lines(o.Get("paths")) {
		sectors, dev, _ := strings.Cut(strings.TrimSpace(l), " ")
		for i, q := range have.Parts {
			if i < len(parts) && path.Base(q.Node) == path.Base(dev) && amount(sectors) == q.Size*(have.Sector/512) {
				out[parts[i].Name] = dev
			}
		}
	}
	return out
}
