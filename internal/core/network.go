package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Editing the network can cut off the only way to reach the server. So every
// change is on trial: unless an administrator confirms it over a connection that
// works, the previous files come back. The trial is saved on disk, so this also
// holds when the service or the server restarts in between.

const (
	ifMain     = "/etc/network/interfaces"
	resolvConf = "/etc/resolv.conf"
	resolvedDr = "/etc/systemd/resolved.conf.d/xnas.conf"
	netPending = stateDir + "/network.json"
	netMark    = " # xNas"
)

type netConfig struct {
	Mode    string   `json:"mode"`    // dhcp or static
	Address string   `json:"address"` // with prefix length, such as 192.168.1.10/24
	Gateway string   `json:"gateway"`
	DNS     []string `json:"dns"` // empty with dhcp: use the servers the router offers
}

type savedFile struct {
	Path string  `json:"path"`
	Old  *string `json:"old"` // nil: the file did not exist
}

type netTrial struct {
	Iface    string      `json:"iface"`
	Manager  string      `json:"manager"`
	Files    []savedFile `json:"files"`
	Deadline time.Time   `json:"deadline"`
}

type netState struct {
	mu    sync.Mutex
	trial *netTrial
	ready bool // applied, and waiting for a confirmation
	undo  bool // being undone
	timer *time.Timer
	err   string
}

// check validates and normalises the settings.
func (n *netConfig) check() error {
	for i, d := range n.DNS {
		a, err := netip.ParseAddr(strings.TrimSpace(d))
		if err != nil || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() {
			return bad("%q is not a DNS server address", d)
		}
		n.DNS[i] = a.String()
	}
	if len(n.DNS) > 3 {
		return bad("use at most three DNS servers")
	}
	if n.Mode == "dhcp" {
		n.Address, n.Gateway = "", ""
		return nil
	}
	if n.Mode != "static" {
		return bad("choose DHCP or a fixed address")
	}
	p, err := netip.ParsePrefix(strings.TrimSpace(n.Address))
	if err != nil || !p.Addr().Is4() {
		return bad("enter an IPv4 address with its prefix length, such as 192.168.1.10/24")
	}
	a := p.Addr()
	if p.Bits() < 8 || a.IsLoopback() || a.IsMulticast() || a.IsUnspecified() || a.As4()[0] == 0 || a.As4()[0] >= 240 {
		return bad("%s cannot be used as a server address", p)
	}
	if p.Bits() < 31 && (a == p.Masked().Addr() || a == lastAddr(p)) {
		return bad("%s is the network or broadcast address of its network", a)
	}
	n.Address = p.String()
	if strings.TrimSpace(n.Gateway) != "" && len(n.DNS) == 0 {
		return bad("enter at least one DNS server, for example the address of your router")
	}
	if n.Gateway = strings.TrimSpace(n.Gateway); n.Gateway != "" {
		g, err := netip.ParseAddr(n.Gateway)
		if err != nil || !g.Is4() {
			return bad("%q is not an IPv4 gateway address", n.Gateway)
		}
		if g == a || !p.Contains(g) || p.Bits() < 31 && (g == p.Masked().Addr() || g == lastAddr(p)) {
			return bad("the gateway %s must be another address in %s", g, p.Masked())
		}
		n.Gateway = g.String()
	}
	return nil
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().As4()
	for i := p.Bits(); i < 32; i++ {
		b[i/8] |= 1 << (7 - i%8)
	}
	return netip.AddrFrom4(b)
}

// ---- /etc/network/interfaces (Debian's default on servers) ----

func ifKeyword(line string) bool {
	f := strings.Fields(line)
	return len(f) > 0 && (slices.Contains([]string{"iface", "auto", "mapping", "source", "source-directory", "template", "rename", "no-auto-down", "no-scripts"}, f[0]) || strings.HasPrefix(f[0], "allow-"))
}

// ifStanza finds "iface <name> inet <method>": its first line and the line after its last option.
func ifStanza(lines []string, name string) (from, to int, method string, err error) {
	from = -1
	for i, l := range lines {
		f := strings.Fields(l)
		if len(f) >= 4 && f[0] == "iface" && f[1] == name && f[2] == "inet" {
			if from >= 0 {
				return 0, 0, "", errors.New("it has several addresses in " + ifMain)
			}
			from, method = i, f[3]
		}
	}
	if from < 0 {
		return -1, -1, "", nil
	}
	to = from + 1
	for i := from + 1; i < len(lines) && !ifKeyword(lines[i]); i++ {
		if t := strings.TrimSpace(lines[i]); t != "" && t[0] != '#' {
			if strings.HasSuffix(t, "\\") {
				return 0, 0, "", errors.New("its settings in " + ifMain + " are written in a form xNas does not edit")
			}
			to = i + 1
		}
	}
	return from, to, method, nil
}

func ifOptions(lines []string) netConfig {
	n := netConfig{DNS: []string{}}
	mask := ""
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "address":
			n.Address = f[1]
		case "netmask":
			mask = f[1]
		case "gateway":
			n.Gateway = f[1]
		case "dns-nameservers", "dns-nameserver":
			n.DNS = append(n.DNS, f[1:]...)
		}
	}
	if n.Address != "" && !strings.Contains(n.Address, "/") && mask != "" {
		if ip := net.ParseIP(mask).To4(); ip != nil {
			ones, _ := net.IPMask(ip).Size()
			mask = fmt.Sprint(ones)
		}
		n.Address += "/" + mask
	}
	return n
}

// setIfupdown returns content with the IPv4 settings of name replaced. Comments,
// other interfaces, IPv6 and options such as bridge ports stay as they are.
func setIfupdown(content, name string, n netConfig) (string, error) {
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	from, to, _, err := ifStanza(lines, name)
	if err != nil {
		return "", err
	}
	out := []string{"iface " + name + " inet " + n.Mode}
	if n.Mode == "static" {
		out = append(out, "    address "+n.Address)
		if n.Gateway != "" {
			out = append(out, "    gateway "+n.Gateway)
		}
	}
	if len(n.DNS) > 0 {
		out = append(out, "    dns-nameservers "+strings.Join(n.DNS, " "))
	}
	if from < 0 {
		out = append([]string{"", "auto " + name}, out...)
		return strings.TrimLeft(strings.Join(append(lines, out...), "\n"), "\n") + "\n", nil
	}
	for _, l := range lines[from+1 : to] {
		if f := strings.Fields(l); len(f) > 0 && slices.Contains([]string{"address", "netmask", "broadcast", "network", "gateway", "dns-nameservers", "dns-nameserver"}, f[0]) {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(slices.Concat(lines[:from], out, lines[to:]), "\n") + "\n", nil
}

// ifFile returns the file that configures name, or "" when none does.
func ifFile(name string) (string, []string) {
	files := []string{ifMain}
	for i := 0; i < len(files) && i < 50; i++ {
		b, err := os.ReadFile(files[i])
		if err != nil {
			continue
		}
		lines := strings.Split(string(b), "\n")
		for _, l := range lines {
			f := strings.Fields(l)
			if len(f) >= 3 && f[0] == "iface" && f[1] == name && f[2] == "inet" {
				return files[i], lines
			}
			if len(f) == 2 && (f[0] == "source" || f[0] == "source-directory") {
				pat := f[1]
				if f[0] == "source-directory" {
					pat += "/*"
				}
				if !filepath.IsAbs(pat) {
					pat = "/etc/network/" + pat
				}
				m, _ := filepath.Glob(pat)
				files = append(files, m...)
			}
		}
	}
	return "", nil
}

// ---- systemd-networkd (cloud images, netplan) ----

func networkdFile(name string) string { return "/etc/systemd/network/05-xnas-" + name + ".network" }

// networkdConfig replaces the IPv4 settings of the file old and keeps its IPv6 settings.
func networkdConfig(name string, n netConfig, old string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by xNas\n[Match]\nName=%s\n", name)
	if m := keyLines(old, "MTUBytes"); len(m) > 0 {
		fmt.Fprintf(&b, "\n[Link]\nMTUBytes=%s\n", m[0])
	}
	b.WriteString("\n[Network]\n")
	dhcp, v6 := map[bool]string{true: "ipv4", false: "no"}, false
	if d := keyLines(old, "DHCP"); len(d) > 0 && (d[0] == "yes" || d[0] == "ipv6") {
		dhcp, v6 = map[bool]string{true: "yes", false: "ipv6"}, true
	}
	fmt.Fprintf(&b, "DHCP=%s\n", dhcp[n.Mode == "dhcp"])
	for _, k := range []string{"Address", "Gateway"} {
		for _, v := range keyLines(old, k) {
			if strings.Contains(v, ":") {
				fmt.Fprintf(&b, "%s=%s\n", k, v)
			}
		}
	}
	if n.Mode == "static" {
		fmt.Fprintf(&b, "Address=%s\n", n.Address)
		if n.Gateway != "" {
			fmt.Fprintf(&b, "Gateway=%s\n", n.Gateway)
		}
	}
	for _, d := range n.DNS {
		fmt.Fprintf(&b, "DNS=%s\n", d)
	}
	if len(n.DNS) > 0 {
		b.WriteString("\n[DHCPv4]\nUseDNS=no\n\n[IPv6AcceptRA]\nUseDNS=no\n")
		if v6 {
			b.WriteString("\n[DHCPv6]\nUseDNS=no\n")
		}
	}
	return b.String()
}

func keyFile(path, key string) []string {
	b, _ := os.ReadFile(path)
	return keyLines(string(b), key)
}

func keyLines(content, key string) (out []string) {
	for _, l := range strings.Split(content, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), key+"="); ok {
			out = append(out, strings.Trim(v, `"`))
		}
	}
	return
}

var inContainer = sync.OnceValue(func() bool {
	_, err := run("systemd-detect-virt", "--container", "--quiet") // fails when it finds none
	return err == nil
})

// netManager says what configures an interface, its current settings, and why it
// cannot be edited, if so.
func netManager(i *net.Interface) (manager string, n netConfig, why string) {
	n = netConfig{Mode: "dhcp", DNS: []string{}}
	if inContainer() {
		return "", n, "This is a container. Change its address on the host, for example under Network in Proxmox."
	}
	link := fmt.Sprintf("/run/systemd/netif/links/%d", i.Index)
	if f := keyFile(link, "NETWORK_FILE"); len(f) > 0 && unitActive("systemd-networkd") {
		for _, k := range []string{"Bridge", "Bond", "VLAN", "VRF", "MACVLAN"} {
			if len(keyFile(f[0], k)) > 0 {
				return "networkd", n, "It belongs to a bridge, bond or VLAN."
			}
		}
		for _, d := range keyFile(f[0], "Destination") {
			if d != "0.0.0.0/0" && d != "::/0" {
				return "networkd", n, "It has extra routes in " + f[0] + "."
			}
		}
		if _, err := os.Stat(fmt.Sprintf("/run/systemd/netif/leases/%d", i.Index)); err != nil {
			n.Mode = "static"
			for _, g := range keyFile(f[0], "Gateway") {
				if !strings.Contains(g, ":") {
					n.Gateway = g
				}
			}
		}
		n.DNS = append(n.DNS, keyFile(f[0], "DNS")...)
		n.Address = firstIPv4(i)
		return "networkd", n, ""
	}
	if unitActive("NetworkManager") {
		return "", n, "NetworkManager controls this server. Change it with nmcli or nmtui."
	}
	if !hasBin("ifup") {
		return "", n, "No supported network service was found."
	}
	file, lines := ifFile(i.Name)
	if file == "" {
		if !physical(i.Name) {
			return "", n, "Another program created this interface."
		}
		return "ifupdown", n, ""
	}
	from, to, method, err := ifStanza(lines, i.Name)
	if err != nil {
		return "ifupdown", n, err.Error()
	}
	if method != "dhcp" && method != "static" {
		return "ifupdown", n, "It belongs to a bridge or another special setup."
	}
	n = ifOptions(lines[from+1 : to])
	n.Mode = method
	if method == "dhcp" {
		n.Address = firstIPv4(i)
	} else if len(n.DNS) == 0 {
		n.DNS = resolvers()
	}
	return "ifupdown", n, ""
}

func firstIPv4(i *net.Interface) string {
	as, _ := i.Addrs()
	for _, a := range as {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLinkLocalUnicast() {
			return p.String()
		}
	}
	return ""
}

func resolvers() []string {
	out := []string{}
	b, _ := os.ReadFile(resolvConf)
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "nameserver" {
			out = append(out, f[1])
		}
	}
	return out
}

// markedLines replaces the lines xNas added to a file that belongs to another program.
func markedLines(content string, add ...string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(content, "\n"), "\n") {
		if !strings.HasSuffix(l, netMark) {
			out = append(out, l)
		}
	}
	for _, a := range add {
		out = append(out, a+netMark)
	}
	return strings.TrimLeft(strings.Join(out, "\n")+"\n", "\n")
}

// netFiles returns the new content of every file to change. nil removes a file.
func netFiles(name, manager string, n netConfig) (map[string]*string, error) {
	files := map[string]*string{}
	set := func(p, s string) { files[p] = &s }
	target, _ := os.Readlink(resolvConf)
	switch manager {
	case "networkd":
		i, err := net.InterfaceByName(name)
		if err != nil {
			return nil, err
		}
		old := ""
		if f := keyFile(fmt.Sprintf("/run/systemd/netif/links/%d", i.Index), "NETWORK_FILE"); len(f) > 0 {
			b, _ := os.ReadFile(f[0])
			old = string(b)
		}
		set(networkdFile(name), networkdConfig(name, n, old))
	case "ifupdown":
		p, _ := ifFile(name)
		if p == "" {
			p = ifMain
		}
		b, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		s, err := setIfupdown(string(b), name, n)
		if err != nil {
			return nil, err
		}
		set(p, s)
		if strings.Contains(target, "systemd/resolve") {
			files[resolvedDr] = nil
			if len(n.DNS) > 0 {
				set(resolvedDr, "# Written by xNas\n[Resolve]\nDNS="+strings.Join(n.DNS, " ")+"\n")
			}
			return files, nil
		}
		// A DHCP client would overwrite the chosen servers, so tell it not to.
		for p, line := range map[string]string{
			"/etc/dhcpcd.conf":        "nohook resolv.conf",
			"/etc/dhcp/dhclient.conf": "supersede domain-name-servers " + strings.Join(n.DNS, ", ") + ";",
		} {
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var add []string
			if n.Mode == "dhcp" && len(n.DNS) > 0 {
				add = []string{line}
			}
			if s := markedLines(string(b), add...); s != string(b) {
				set(p, s)
			}
		}
	default:
		return nil, bad("this interface cannot be changed here")
	}
	if len(n.DNS) > 0 && target == "" { // a plain file that no resolver service writes
		b, _ := os.ReadFile(resolvConf)
		var out []string
		for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(l), "nameserver") {
				out = append(out, l)
			}
		}
		for _, d := range n.DNS {
			out = append(out, "nameserver "+d)
		}
		set(resolvConf, strings.TrimLeft(strings.Join(out, "\n")+"\n", "\n"))
	}
	return files, nil
}

func hasDir(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

func putFile(p string, s *string) error {
	if s == nil {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if d := filepath.Dir(p); !hasDir(d) {
		if err := errors.Join(os.MkdirAll(d, 0o755), os.Chmod(d, 0o755)); err != nil { // the umask is stricter
			return err
		}
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	return writeAtomic(p, []byte(*s), mode)
}

// outside runs a program in its own systemd unit. A DHCP client started by ifup
// has to outlive xNas and must not inherit its sandbox.
func outside(args ...string) error {
	p, err := lookBin(args[0])
	if err != nil {
		return err
	}
	a := append([]string{"--quiet", "--wait", "--collect", "-p", "KillMode=process", "-p", "RuntimeMaxSec=80", "--", p}, args[1:]...)
	_, err = runCmd(bg, cmdOpts{timeout: 90 * time.Second}, "systemd-run", a...)
	return err
}

// switchNet takes the interface down with its old settings, calls write, and brings it up.
func switchNet(name, manager string, write func() error) error {
	if manager == "ifupdown" {
		outside("ifdown", "--force", name)
		run("ip", "-4", "addr", "flush", "dev", name)
	}
	err := write()
	if manager == "networkd" {
		_, e1 := run("networkctl", "reload")
		_, e2 := run("networkctl", "reconfigure", name)
		return errors.Join(err, e1, e2)
	}
	err = errors.Join(err, outside("ifup", name))
	if unitActive("systemd-resolved") {
		run("systemctl", "restart", "systemd-resolved")
	}
	return err
}

// waitAddr waits until the interface has the wanted address, or any for DHCP.
func waitAddr(name string, n netConfig) error {
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		if i, err := net.InterfaceByName(name); err == nil {
			if a := firstIPv4(i); a != "" && (n.Mode == "dhcp" || a == n.Address) {
				return nil
			}
		}
	}
	if n.Mode == "dhcp" {
		return errors.New("no DHCP server answered")
	}
	return errors.New("the address was not accepted")
}

type netReq struct {
	netConfig
	Seconds int `json:"seconds"` // how long to wait for the confirmation
}

func (c *Core) setNetwork(r *http.Request, in netReq) (any, error) {
	name := r.PathValue("name")
	i, err := net.InterfaceByName(name)
	if err != nil {
		return nil, errNotFound
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	if in.Seconds == 0 {
		in.Seconds = 120
	}
	if in.Seconds < 20 || in.Seconds > 600 {
		return nil, bad("the waiting time must be between 20 and 600 seconds")
	}
	manager, _, why := netManager(i)
	if why != "" {
		return nil, conflict("%s", why)
	}
	files, err := netFiles(name, manager, in.netConfig)
	if err != nil {
		return nil, err
	}
	s := &c.net
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trial != nil {
		return nil, conflict("confirm or undo the previous network change first")
	}
	t := &netTrial{Iface: name, Manager: manager}
	for p := range files {
		f := savedFile{Path: p}
		if b, err := os.ReadFile(p); err == nil {
			o := string(b)
			f.Old = &o
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		t.Files = append(t.Files, f)
	}
	b, _ := json.Marshal(t)
	if err := writeAtomic(netPending, b, 0o600); err != nil {
		return nil, err
	}
	s.trial, s.ready, s.err = t, false, ""
	before, _ := os.ReadFile(resolvConf)
	go func() {
		time.Sleep(time.Second) // let the answer reach the browser
		err := switchNet(name, manager, func() error {
			var errs []error
			for p, f := range files {
				if p != resolvConf {
					errs = append(errs, putFile(p, f))
				}
			}
			return errors.Join(errs...)
		})
		if err == nil {
			err = waitAddr(name, in.netConfig)
		}
		if f, ok := files[resolvConf]; ok && err == nil {
			err = putFile(resolvConf, f) // last, because stopping a DHCP client rewrites it
		} else if err == nil && manager == "ifupdown" && in.Mode == "dhcp" {
			// The client writes the router's servers shortly after it sets the address.
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
				if b, _ := os.ReadFile(resolvConf); len(resolvers()) > 0 && !bytes.Equal(b, before) {
					break
				}
			}
		}
		if err != nil {
			c.undoNetwork(t, "The change did not work, so the previous settings are back: "+err.Error())
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.trial != t {
			return
		}
		d := time.Duration(in.Seconds) * time.Second
		s.ready, t.Deadline = true, time.Now().Add(d)
		s.timer = time.AfterFunc(d, func() {
			c.undoNetwork(t, "Nobody confirmed the change in time, so the previous settings are back.")
		})
	}()
	return map[string]any{"seconds": in.Seconds}, nil
}

// undoNetwork restores the previous files. why is shown to administrators.
func (c *Core) undoNetwork(t *netTrial, why string) {
	s := &c.net
	s.mu.Lock()
	if s.trial != t || s.undo {
		s.mu.Unlock()
		return // confirmed or undone in the meantime
	}
	s.ready, s.undo = false, true
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()
	put := func(only string) error {
		var errs []error
		for _, f := range t.Files {
			if only == "" || f.Path == only {
				errs = append(errs, putFile(f.Path, f.Old))
			}
		}
		return errors.Join(errs...)
	}
	err := errors.Join(switchNet(t.Iface, t.Manager, func() error { return put("") }), put(resolvConf))
	if err != nil {
		log.Printf("network: restoring %s: %v", t.Iface, err)
		why += " Restoring reported: " + err.Error()
	}
	audit("system", "", "network "+t.Iface+" restored", nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	os.Remove(netPending)
	s.trial, s.undo, s.err, s.timer = nil, false, why, nil
}

func (c *Core) keepNetwork(r *http.Request) (any, error) {
	s := &c.net
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trial == nil || !s.ready {
		return nil, conflict("there is no network change to confirm")
	}
	if err := os.Remove(netPending); err != nil {
		return nil, err
	}
	s.timer.Stop()
	s.trial, s.ready, s.timer = nil, false, nil
	return nil, nil
}

func (c *Core) cancelNetwork(r *http.Request) (any, error) {
	c.net.mu.Lock()
	t, ready := c.net.trial, c.net.ready
	c.net.mu.Unlock()
	if t == nil || !ready {
		return nil, conflict("there is no network change to undo")
	}
	go func() {
		time.Sleep(time.Second)
		c.undoNetwork(t, "")
	}()
	return nil, nil
}

// resumeNetwork undoes a change that was still unconfirmed when xNas stopped.
func (c *Core) resumeNetwork(ctx context.Context) {
	b, err := os.ReadFile(netPending)
	if err != nil {
		return
	}
	t := &netTrial{}
	if err := json.Unmarshal(b, t); err != nil || t.Iface == "" {
		log.Printf("network: unreadable %s: %v", netPending, err)
		os.Rename(netPending, netPending+".bad")
		return
	}
	c.net.trial = t
	// Repair the files at once, for whatever reads them next. Then let the system
	// finish its own network start before switching.
	for _, f := range t.Files {
		putFile(f.Path, f.Old)
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			c.undoNetwork(t, "The server restarted before the change was confirmed, so the previous settings are back.")
		}
	}()
}

type netWaiting struct {
	Iface string `json:"iface"`
	Left  int    `json:"left"` // seconds
}

func (s *netState) waiting() *netWaiting {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trial == nil || !s.ready {
		return nil
	}
	return &netWaiting{s.trial.Iface, max(0, int(time.Until(s.trial.Deadline).Seconds()))}
}

func (s *netState) lastError() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}
