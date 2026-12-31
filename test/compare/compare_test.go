//go:build lab

package compare

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/pkg/engine"
)

var systems = []string{"debian", "ubuntu", "alma", "alma10", "alpine"}

// batch is how many cases of a system run at once: each has two containers.
const batch = 40

var (
	//go:embed main.star.tmpl
	courseText string
	courseTmpl = template.Must(template.New("main.star").Parse(courseText))
	//go:embed state.sh
	stateScript string
)

// booted bounds how many batches have hosts with an init system: a few hundred
// of systemd reach the limit of the kernel for inotify, and do not start.
var booted = make(chan struct{}, 2)

// busy bounds how many commands of docker run at once, over all systems.
var busy = make(chan struct{}, 16)

func docker(stdin string, args ...string) (string, error) {
	busy <- struct{}{}
	defer func() { <-busy }()
	c := exec.Command("docker", args...) //nolint:gosec // the harness writes them
	c.Stdin = strings.NewReader(stdin)
	out, err := c.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func must(t *testing.T, args ...string) string {
	t.Helper()
	out, err := docker("", args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// each runs f for every index at the same time, and fails with their errors.
func each(t *testing.T, n int, f func(int) error) {
	t.Helper()
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = f(i) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// pair is a case with its two hosts.
type pair struct {
	*testCase
	name  string // of the hosts, for both programs
	ids   [2]string
	ports [2]int
	seen  [2]observed // by sidera, by Ansible
}

// TestCompare runs the cases on all systems. CASE has a part of the names of
// those to run, and SYSTEM one of the systems.
func TestCompare(t *testing.T) {
	all, err := readCases()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	makeKey(t, dir)
	must(t, "build", "-q", "-t", "sidera-compare-ansible", "ansible")
	for _, system := range systems {
		if s := os.Getenv("SYSTEM"); s != "" && s != system {
			continue
		}
		var cases []*testCase
		for _, c := range all {
			if strings.Contains(c.id, os.Getenv("CASE")) && (len(c.On) == 0 || slices.Contains(c.On, system)) {
				cases = append(cases, c)
			}
		}
		t.Run(system, func(t *testing.T) {
			t.Parallel()
			image := "sidera-compare-" + system
			must(t, "build", "-q", "-t", image, "-f", "targets/"+system+".Dockerfile", filepath.Join(dir, "key"))
			net := newNetwork(t, image)
			for part := range slices.Chunk(cases, batch) {
				runBatch(t, system, image, dir, net, part)
			}
		})
	}
}

// network is a container whose network all hosts of a system share, each with a
// port of its own. A network for each would come and go hundreds of times, and
// Chrome drops its connections whenever that happens on its computer.
type network struct {
	id, ip string
	port   int // the last one given
}

func newNetwork(t *testing.T, image string) *network {
	t.Helper()
	n := &network{port: 2200}
	n.id = must(t, "run", "-d", "--rm", "--label", "sidera-compare", "--hostname", "target", image, "sleep", "infinity")
	t.Cleanup(func() { _, _ = docker("", "rm", "-f", n.id) })
	n.ip = must(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", n.id)
	return n
}

// makeKey makes the key of this run, whose public half goes into the images.
func makeKey(t *testing.T, dir string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "compare")
	if err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "key"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "id"), pem.EncodeToMemory(block))
	write(t, filepath.Join(dir, "key", "id.pub"), ssh.MarshalAuthorizedKey(sp))
}

// runBatch makes two hosts for each case, has both programs simulate, run and
// run again at the same time, and reports how they differ.
func runBatch(t *testing.T, system, image, dir string, net *network, cases []*testCase) {
	t.Helper()
	work, pairs := t.TempDir(), make([]*pair, len(cases))
	for i, c := range cases {
		pairs[i] = &pair{testCase: c, name: fmt.Sprintf("h%d", i), ports: [2]int{net.port + 1, net.port + 2}}
		net.port += 2
		for _, port := range pairs[i].ports {
			write(t, filepath.Join(work, strconv.Itoa(port)), []byte("Port "+strconv.Itoa(port)+"\n"))
		}
	}
	boots := slices.ContainsFunc(cases, func(c *testCase) bool { return c.init })
	if boots {
		booted <- struct{}{}
	}
	defer func() {
		var ids []string
		for _, p := range pairs {
			for _, id := range p.ids {
				if id != "" {
					ids = append(ids, id)
				}
			}
		}
		// it takes seconds: the next batch need not wait for it
		gone := make(chan struct{})
		go func() {
			defer close(gone)
			if len(ids) > 0 {
				_, _ = docker("", append([]string{"rm", "-f"}, ids...)...)
			}
			if boots {
				<-booted
			}
		}()
		t.Cleanup(func() { <-gone })
	}()
	hosts := func(f func(p *pair, who int) error) {
		t.Helper()
		each(t, 2*len(pairs), func(i int) error {
			if err := f(pairs[i/2], i%2); err != nil {
				return fmt.Errorf("%s: %w", pairs[i/2].id, err)
			}
			return nil
		})
	}
	hosts(func(p *pair, who int) (err error) {
		args := []string{"run", "-d", "--rm", "--label", "sidera-compare", "--network", "container:" + net.id, "-v", filepath.Join(work, strconv.Itoa(p.ports[who])) + ":/etc/ssh/lab_port:ro"}
		if p.init {
			args = append(args, "--cgroupns=private", "--cap-add", "SYS_ADMIN", "--security-opt", "apparmor=unconfined", "--tmpfs", "/run", "--tmpfs", "/run/lock", image, "sh", "-c")
			if system == "alpine" {
				args = append(args, "mkdir -p /run/openrc && touch /run/openrc/softlevel && /usr/sbin/sshd && while :; do sleep 1; done")
			} else {
				args = append(args, "mount -o remount,rw /sys/fs/cgroup && exec /sbin/init")
			}
		} else {
			args = append(args, image)
		}
		if p.ids[who], err = docker("", args...); err != nil {
			return err
		}
		if p.init && system != "alpine" {
			if _, err := docker("", "exec", p.ids[who], "sh", "-c", "for i in $(seq 120); do case $(systemctl is-system-running) in running|degraded) exit 0;; esac; sleep 0.5; done; exit 1"); err != nil {
				return err
			}
		}
		_, err = docker("set -e\nmkdir -p /srv/case\ncd /srv/case\n"+p.Before, "exec", "-i", p.ids[who], "sh")
		return err
	})
	look := func(when int) {
		t.Helper()
		hosts(func(p *pair, who int) (err error) {
			p.seen[who].states[when], err = docker(stateScript, append([]string{"exec", "-i", p.ids[who], "sh", "-s", "--"}, p.state...)...)
			return err
		})
	}
	look(0)
	for _, p := range pairs {
		if p.seen[0].states[0] != p.seen[1].states[0] {
			t.Fatalf("%s: the hosts are not the same before:\n%s", p.id, lineDiff(p.seen[0].states[0], p.seen[1].states[0]))
		}
	}

	// both programs go through the three runs at the same time
	s, a := bySidera(t, filepath.Join(work, "sidera"), dir, net, pairs), byAnsible(t, filepath.Join(work, "ansible"), dir, net, pairs)
	for run := range 3 {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for who, f := range []func(int) (map[string]outcome, error){s, a} {
			wg.Go(func() {
				out, err := f(run)
				errs[who] = err
				for _, p := range pairs {
					o, ok := out[p.name]
					if !ok && err == nil {
						errs[who] = fmt.Errorf("%s says nothing of %s", []string{"sidera", "ansible"}[who], p.id)
					}
					p.seen[who].outcomes[run] = o
				}
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		look(run + 1)
	}
	for _, p := range pairs {
		t.Run(p.id, func(t *testing.T) {
			for _, w := range verdict(p.testCase, system, differences(p.seen[0], p.seen[1])) {
				t.Errorf("%s\n%s\n%s\n%v", w, p.Before, p.Sidera, p.Ansible)
			}
		})
	}
}

// bySidera makes a project with a course that has each host run its case.
func bySidera(t *testing.T, dir, keys string, net *network, pairs []*pair) func(run int) (map[string]outcome, error) {
	t.Helper()
	if err := os.CopyFS(dir, os.DirFS("files")); err != nil {
		t.Fatal(err)
	}
	type entry struct{ Func, Host, Call, Value string }
	var entries []entry
	fleet := struct {
		Hosts []map[string]any `json:"hosts"`
	}{}
	for _, p := range pairs {
		call := strings.TrimSuffix(strings.TrimSpace(p.Sidera), ")")
		e := entry{Func: "case_" + p.name, Host: p.name, Call: call + `, _become = "root")`}
		if p.Value != nil {
			e.Value = "str(" + p.Value.Sidera + ")"
		}
		entries = append(entries, e)
		fleet.Hosts = append(fleet.Hosts, map[string]any{"name": p.name, "address": net.ip, "port": p.ports[0], "user": "deploy", "become": "sudo"})
	}
	var course strings.Builder
	if err := courseTmpl.Execute(&course, entries); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(fleet)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "main.star"), []byte(course.String()))
	write(t, filepath.Join(dir, "fleet.json"), b)
	write(t, filepath.Join(dir, "sidera.yaml"), []byte(fmt.Sprintf("ssh:\n  identities: [%s]\n  known_hosts: [%s]\n", filepath.Join(keys, "id"), filepath.Join(dir, "known_hosts"))))
	p, err := engine.Open(dir, engine.Options{State: "none"})
	if err != nil {
		t.Fatal(err)
	}
	return func(run int) (map[string]outcome, error) {
		mode := engine.Apply
		if run == 0 {
			mode = engine.Simulate
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		r, err := p.Run(ctx, engine.Run{File: filepath.Join(dir, "main.star"), Fleet: []string{filepath.Join(dir, "fleet.json")}, Mode: mode, AcceptNewHostKeys: true, Params: map[string]string{"real": strconv.FormatBool(run > 0)}, Dir: filepath.Join(dir, "runs"), Forks: len(pairs)})
		if err != nil {
			return nil, fmt.Errorf("sidera: %w", err)
		}
		b, err := json.Marshal(r.Value)
		if err != nil {
			return nil, err
		}
		out := map[string]outcome{}
		return out, json.Unmarshal(b, &out)
	}
}

// told is what the last task of each host prints.
var told = regexp.MustCompile(`@@(h[0-9]+):([A-Za-z0-9+/=]+)@@`)

// byAnsible makes a file of tasks for each host, and runs them in the container
// of Ansible.
func byAnsible(t *testing.T, dir, keys string, net *network, pairs []*pair) func(run int) (map[string]outcome, error) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "tasks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(dir, "files"), os.DirFS("files")); err != nil {
		t.Fatal(err)
	}
	inventory := map[string]any{}
	for _, p := range pairs {
		inventory[p.name] = map[string]any{"ansible_host": "127.0.0.1", "ansible_port": p.ports[1], "ansible_user": "deploy", "ansible_ssh_private_key_file": "/tmp/id", "facts": !slices.Equal(p.state, []string{"files"})}
		task := map[string]any{"name": p.id, "register": "r", "ignore_errors": true}
		for k, v := range p.Ansible {
			task[k] = v
		}
		value := "''"
		if p.Value != nil {
			value = "(" + p.Value.Ansible + ") | string"
		}
		// the message only: a traceback would show source
		tell := map[string]any{"name": "tell", "ansible.builtin.debug": map[string]any{
			"msg": "@@" + p.name + ":{{ {'ok': r is not failed, 'changed': r is changed, 'msg': (r.msg | default('') | string)[:300], 'value': '' if r is failed else " + value + "} | to_json | b64encode }}@@",
		}}
		b, err := json.Marshal([]any{task, tell})
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "tasks", p.name+".yml"), b)
	}
	b, err := json.Marshal(map[string]any{"all": map[string]any{"hosts": inventory}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "inventory.json"), b)
	for _, f := range []string{"ansible.cfg", "play.yml"} {
		b, err := os.ReadFile(filepath.Join("ansible", f))
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, f), b)
	}
	return func(run int) (map[string]outcome, error) {
		script := "cp /key /tmp/id && chmod 600 /tmp/id && ansible-playbook /work/play.yml"
		if run == 0 {
			script += " --check"
		}
		said, err := docker("", "run", "--rm", "--label", "sidera-compare", "--network", "container:"+net.id, "-v", dir+":/work:ro", "-v", filepath.Join(keys, "id")+":/key:ro",
			"-e", "ANSIBLE_CONFIG=/work/ansible.cfg", "-e", "PYTHONWARNINGS=ignore", "sidera-compare-ansible", "sh", "-c", script)
		out := map[string]outcome{}
		for _, m := range told.FindAllStringSubmatch(said, -1) {
			b, err := base64.StdEncoding.DecodeString(m[2])
			if err != nil {
				return nil, err
			}
			var o outcome
			if err := json.Unmarshal(b, &o); err != nil {
				return nil, err
			}
			out[m[1]] = o
		}
		if err == nil && len(out) < len(pairs) {
			err = fmt.Errorf("ansible says nothing of some cases:\n%s", said)
		}
		return out, err
	}
}
