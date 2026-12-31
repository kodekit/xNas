package core

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- metrics ----

type sample struct {
	CPU float64 `json:"cpu"`
	Mem float64 `json:"mem"`
	Rx  float64 `json:"rx"`
	Tx  float64 `json:"tx"`
}

type metrics struct {
	mu       sync.Mutex
	hist     []sample
	memUsed  int64
	memTotal int64
}

func newMetrics() *metrics { return &metrics{} }

func cpuTimes() (busy, total uint64) {
	b, _ := os.ReadFile("/proc/stat")
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 9 {
		return
	}
	for i, s := range f[1:9] {
		v, _ := strconv.ParseUint(s, 10, 64)
		total += v
		if i != 3 && i != 4 {
			busy += v
		}
	}
	return
}

func memInfo() (used, total int64) {
	b, _ := os.ReadFile("/proc/meminfo")
	m := map[string]int64{}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) >= 2 {
			m[f[0]], _ = strconv.ParseInt(f[1], 10, 64)
		}
	}
	total = m["MemTotal:"] << 10
	return total - m["MemAvailable:"]<<10, total
}

// physical reports real network ports, so container bridges are not counted twice.
func physical(name string) bool {
	_, err := os.Stat("/sys/class/net/" + name + "/device")
	return err == nil
}

func netTotals() (rx, tx uint64) {
	es, _ := os.ReadDir("/sys/class/net")
	any := false
	read := func(only bool) {
		for _, e := range es {
			if e.Name() == "lo" || only && !physical(e.Name()) {
				continue
			}
			any = true
			rx += readUint("/sys/class/net/" + e.Name() + "/statistics/rx_bytes")
			tx += readUint("/sys/class/net/" + e.Name() + "/statistics/tx_bytes")
		}
	}
	if read(true); !any {
		read(false)
	}
	return
}

func readUint(p string) uint64 {
	b, _ := os.ReadFile(p)
	v, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return v
}

func (m *metrics) loop(ctx context.Context) {
	const step = 3 * time.Second
	pb, pt := cpuTimes()
	pr, px := netTotals()
	last := time.Now()
	t := time.NewTicker(step)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		b, tot := cpuTimes()
		rx, tx := netTotals()
		used, total := memInfo()
		sec := time.Since(last).Seconds()
		last = time.Now()
		s := sample{}
		if tot > pt && b >= pb {
			s.CPU = float64(b-pb) / float64(tot-pt) * 100
		}
		if total > 0 {
			s.Mem = float64(used) / float64(total) * 100
		}
		if rx >= pr && tx >= px && sec > 0 {
			s.Rx, s.Tx = float64(rx-pr)/sec, float64(tx-px)/sec
		}
		pb, pt, pr, px = b, tot, rx, tx
		m.mu.Lock()
		m.hist = append(m.hist, s)
		if len(m.hist) > 60 {
			m.hist = slices.Clone(m.hist[len(m.hist)-60:])
		}
		m.memUsed, m.memTotal = used, total
		m.mu.Unlock()
	}
}

// ---- SMART ----

type smartInfo struct {
	State   string    `json:"state"` // passed, failing, unknown, asleep
	Temp    int       `json:"temp"`
	Hours   int       `json:"hours"`
	Realloc int64     `json:"realloc"`
	Pending int64     `json:"pending"`
	At      time.Time `json:"at"`
}

func parseSmart(out string) *smartInfo {
	var v struct {
		Status *struct{ Passed bool } `json:"smart_status"`
		Temp   struct{ Current int }  `json:"temperature"`
		Hours  struct{ Hours int }    `json:"power_on_time"`
		Attrs  struct {
			Table []struct {
				ID  int
				Raw struct{ Value int64 }
			}
		} `json:"ata_smart_attributes"`
	}
	if json.Unmarshal([]byte(out), &v) != nil {
		return &smartInfo{State: "unknown"}
	}
	s := &smartInfo{State: "unknown", Temp: v.Temp.Current, Hours: v.Hours.Hours}
	if v.Status != nil {
		s.State = "failing"
		if v.Status.Passed {
			s.State = "passed"
		}
	}
	for _, a := range v.Attrs.Table {
		switch a.ID {
		case 5:
			s.Realloc = a.Raw.Value
		case 197:
			s.Pending = a.Raw.Value
		}
	}
	return s
}

func smartKey(serial, path string) string {
	if serial != "" {
		return serial
	}
	return path
}

func (c *Core) smartFor(serial, path string) *smartInfo {
	c.smartMu.Lock()
	defer c.smartMu.Unlock()
	return c.smart[smartKey(serial, path)]
}

// smartLoop reads health data every 30 minutes without waking sleeping drives.
func (c *Core) smartLoop(ctx context.Context) {
	if !hasBin("smartctl") {
		return
	}
	for {
		scan, _ := scanBlocks()
		for _, b := range scan {
			if b.Type != "disk" {
				continue
			}
			// smartctl encodes findings in its exit code, so the JSON decides.
			out, err := runCmd(ctx, cmdOpts{timeout: 45 * time.Second}, "smartctl", "-j", "-H", "-A", "-i", "-n", "standby,3", b.Path)
			k := smartKey(b.Serial, b.Path)
			c.smartMu.Lock()
			if ee, ok := err.(*exitError); ok && ee.code == 3 {
				if old := c.smart[k]; old == nil {
					c.smart[k] = &smartInfo{State: "asleep", At: time.Now()}
				}
			} else {
				s := parseSmart(out)
				s.At = time.Now()
				c.smart[k] = s
			}
			c.smartMu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Minute):
		}
	}
}

// ---- alerts ----

type alert struct {
	Level string `json:"level"` // error, warning
	Text  string `json:"text"`
	Page  string `json:"page"`
}

func (c *Core) alerts() []alert {
	out := []alert{}
	add := func(l, p, f string, a ...any) { out = append(out, alert{l, fmt.Sprintf(f, a...), p}) }
	s, rt := c.st.get(), c.runtime()
	for _, d := range c.diskViews() {
		switch {
		case d.Status.State == stMissing && !d.Detached:
			add("error", "disks", "Disk %s is missing. Its shares are offline.", d.Name)
		case d.Status.State == stMismatch || d.Status.State == stConflict:
			add("error", "disks", "Disk %s needs review: %s.", d.Name, d.Status.Reason)
		case d.Status.State == stOK && !d.Status.Mounted && !d.Detached:
			add("error", "disks", "Disk %s is attached but not mounted: %s", d.Name, d.Status.Reason)
		case d.Status.Mounted && d.Status.Total > 0 && d.Role != RoleParity && d.Status.Free < d.Status.Total/20:
			add("warning", "disks", "Disk %s is almost full.", d.Name)
		}
		if m := d.Smart; m != nil {
			if m.State == "failing" {
				add("error", "disks", "Disk %s reports a failing SMART status. Copy its data now.", d.Name)
			} else if m.Pending > 0 || m.Realloc > 0 {
				add("warning", "disks", "Disk %s has %d reallocated and %d pending sectors.", d.Name, m.Realloc, m.Pending)
			}
		}
	}
	for _, p := range s.Pools {
		if st := rt.Pools[p.ID]; !st.Mounted && !p.Detached {
			add("error", "pools", "Pool %s is offline: %s.", p.Name, st.Reason)
		}
	}
	for _, a := range s.Arrays {
		if a.LastProblem != "" {
			add("error", "pools", "%s: %s", a.Name, a.LastProblem)
		} else if a.LastSync.IsZero() {
			add("warning", "pools", "Pool %s has no parity yet. Run the first sync.", a.Name)
		} else if a.SyncAt.Every != "off" && time.Since(a.LastSync) > 8*24*time.Hour {
			add("warning", "pools", "The last parity sync of %s is more than a week old.", a.Name)
		}
	}
	for _, t := range s.Tasks {
		if !t.LastRun.IsZero() && !t.LastOK {
			add("warning", "sync", "Sync task %s failed: %s", t.Name, t.LastDetail)
		}
	}
	for _, u := range s.Users {
		if u.NeedsPassword {
			add("warning", "users", "User %s needs a new password after the restore.", u.Name)
		}
	}
	for k, e := range rt.Errors {
		add("error", "shares", "%s: %s", k, e)
	}
	for _, p := range c.gen.drifted() {
		add("warning", "settings", "%s was changed outside xNas and is no longer updated.", p)
	}
	return out
}

// ---- API ----

func osName() string {
	b, _ := os.ReadFile("/etc/os-release")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return "Linux"
}

func uptime() int64 {
	b, _ := os.ReadFile("/proc/uptime")
	f, _, _ := strings.Cut(string(b), ".")
	n, _ := strconv.ParseInt(f, 10, 64)
	return n
}

type serviceView struct {
	Name  string `json:"name"`
	Unit  string `json:"unit"`
	State string `json:"state"` // running, stopped, missing
}

var services = []serviceView{{Name: "SMB", Unit: "smbd"}, {Name: "NFS", Unit: "nfs-server"}, {Name: "Docker", Unit: "docker"}}

func serviceViews() []serviceView {
	out := slices.Clone(services)
	for i := range out {
		st, _ := run("systemctl", "show", "-p", "LoadState,ActiveState", "--value", out[i].Unit)
		switch {
		case !strings.Contains(st, "loaded"):
			out[i].State = "missing"
		case slices.Contains(strings.Fields(st), "active"):
			out[i].State = "running"
		default:
			out[i].State = "stopped"
		}
	}
	return out
}

func (c *Core) overview(r *http.Request) (any, error) {
	host, _ := os.Hostname()
	c.met.mu.Lock()
	hist, used, total := slices.Clone(c.met.hist), c.met.memUsed, c.met.memTotal
	c.met.mu.Unlock()
	return map[string]any{
		"hostname": host, "os": osName(), "arch": runtime.GOARCH, "uptime": uptime(), "cores": runtime.NumCPU(), "version": Version,
		"history": hist, "memUsed": used, "memTotal": total,
		"alerts": c.alerts(), "services": serviceViews(), "disks": c.diskViews(), "pools": c.poolViews(), "shares": c.shareViews(), "jobs": c.jobs.all()[:min(6, len(c.jobs.all()))],
	}, nil
}

// pulse is the light request that every page polls.
func (c *Core) pulse(r *http.Request) (any, error) {
	run := []*Job{}
	for _, j := range c.jobs.all() {
		if j.State == "running" {
			run = append(run, j)
		}
	}
	c.met.mu.Lock()
	defer c.met.mu.Unlock()
	return map[string]any{"alerts": c.alerts(), "running": run, "network": c.net.waiting(), "history": c.met.hist, "memUsed": c.met.memUsed, "memTotal": c.met.memTotal, "uptime": uptime()}, nil
}

func (c *Core) serviceAction(r *http.Request) (any, error) {
	unit, act := r.PathValue("unit"), r.PathValue("action")
	if !slices.ContainsFunc(services, func(s serviceView) bool { return s.Unit == unit }) {
		return nil, errNotFound
	}
	flag := "/run/xnas/stopped-" + unit
	switch act {
	case "start", "restart":
		os.Remove(flag)
	case "stop":
		os.WriteFile(flag, nil, 0o600)
	default:
		return nil, bad("unknown action")
	}
	units := []string{unit}
	if unit == "docker" && act == "stop" {
		units = append(units, "docker.socket") // otherwise the socket starts it again
	}
	_, err := runCmd(bg, cmdOpts{timeout: 100 * time.Second}, "systemctl", append([]string{act}, units...)...)
	return nil, err
}

func (c *Core) network(r *http.Request) (any, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	type iface struct {
		Name     string    `json:"name"`
		MAC      string    `json:"mac"`
		MTU      int       `json:"mtu"`
		Up       bool      `json:"up"`
		Speed    int       `json:"speed"`
		Addrs    []string  `json:"addrs"`
		Physical bool      `json:"physical"`
		Rx       uint64    `json:"rx"`
		Tx       uint64    `json:"tx"`
		Editable bool      `json:"editable"`
		Why      string    `json:"why"` // why it cannot be edited
		Config   netConfig `json:"config"`
	}
	out := []iface{}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 {
			continue
		}
		d := "/sys/class/net/" + i.Name
		v := iface{Name: i.Name, MAC: i.HardwareAddr.String(), MTU: i.MTU, Up: i.Flags&net.FlagRunning != 0, Addrs: []string{}, Physical: physical(i.Name),
			Rx: readUint(d + "/statistics/rx_bytes"), Tx: readUint(d + "/statistics/tx_bytes")}
		if b, err := os.ReadFile(d + "/speed"); err == nil {
			v.Speed, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		as, _ := i.Addrs()
		for _, a := range as {
			v.Addrs = append(v.Addrs, a.String())
		}
		_, v.Config, v.Why = netManager(&i)
		v.Editable = v.Why == ""
		out = append(out, v)
	}
	gw := ""
	b, _ := os.ReadFile("/proc/net/route")
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) > 3 && f[1] == "00000000" && len(f[2]) == 8 {
			n, _ := strconv.ParseUint(f[2], 16, 32)
			gw = fmt.Sprintf("%d.%d.%d.%d", byte(n), byte(n>>8), byte(n>>16), byte(n>>24))
			break
		}
	}
	return map[string]any{"interfaces": out, "gateway": gw, "dns": resolvers(), "error": c.net.lastError()}, nil
}

var logSources = map[string][]string{
	"xnas": {"-u", "xnas-core", "-u", "xnas-web"}, "smb": {"-u", "smbd"}, "nfs": {"-u", "nfs-server", "-u", "nfs-mountd"},
	"docker": {"-u", "docker"}, "kernel": {"-k"}, "system": {"-p", "warning"},
}

func (c *Core) logs(r *http.Request) (any, error) {
	src := r.URL.Query().Get("source")
	if src == "audit" {
		b, err := os.Open(stateDir + "/audit.log")
		if err != nil {
			return map[string]any{"entries": []auditEntry{}}, nil
		}
		defer b.Close()
		if st, _ := b.Stat(); st.Size() > 256<<10 {
			b.Seek(-256<<10, 2)
		}
		out := []auditEntry{}
		sc := bufio.NewScanner(b)
		for sc.Scan() {
			var e auditEntry
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				out = append(out, e)
			}
		}
		slices.Reverse(out)
		return map[string]any{"entries": out[:min(300, len(out))]}, nil
	}
	args := logSources[src]
	if args == nil {
		return nil, bad("unknown log")
	}
	out, err := run("journalctl", append([]string{"--no-pager", "-n", "400", "-o", "short-iso"}, args...)...)
	return map[string]string{"text": out}, err
}

func (c *Core) power(r *http.Request) (any, error) {
	act := r.PathValue("action")
	if act != "reboot" && act != "poweroff" {
		return nil, errNotFound
	}
	for _, j := range c.jobs.all() {
		if j.State == "running" && !j.CanStop {
			return nil, conflict("wait for “%s” to finish", j.Title)
		}
	}
	_, err := run("systemctl", "--no-block", act)
	return nil, err
}

func (c *Core) settings(r *http.Request) (any, error) {
	files, _ := filepath.Glob(stateDir + "/backups/xnas-*.json")
	slices.Reverse(files)
	names := []string{}
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	return map[string]any{"settings": c.st.get().Settings, "backups": names, "drift": c.gen.drifted(), "services": serviceViews(), "disks": c.diskViews(), "version": Version}, nil
}
