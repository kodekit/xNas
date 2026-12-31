package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const dockerSock = "/var/run/docker.sock"

// dockerClient speaks the Docker Engine API over its local socket.
type dockerClient struct {
	hc *http.Client
	mu sync.Mutex
	// last CPU sample per container, used to compute a rate without waiting
	prev map[string]cpuSample
}

type cpuSample struct{ total, system uint64 }

func newDocker() *dockerClient {
	return &dockerClient{prev: map[string]cpuSample{}, hc: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", dockerSock)
		}, MaxIdleConns: 8, IdleConnTimeout: 60 * time.Second}}}
}

func (d *dockerClient) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := d.hc.Do(req)
	if err != nil {
		var ne *net.OpError
		if errors.As(err, &ne) {
			return nil, conflict("Docker is not running")
		}
		return nil, err
	}
	if res.StatusCode >= 400 {
		defer res.Body.Close()
		var m struct{ Message string }
		json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&m)
		if m.Message == "" {
			m.Message = res.Status
		}
		return nil, conflict("Docker: %s", m.Message)
	}
	return res, nil
}

func (d *dockerClient) call(method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	res, err := d.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out == nil {
		io.Copy(io.Discard, res.Body)
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (d *dockerClient) running() bool {
	if _, err := os.Stat(dockerSock); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(bg, 2*time.Second)
	defer cancel()
	res, err := d.do(ctx, "GET", "/_ping", nil)
	if err == nil {
		res.Body.Close()
	}
	return err == nil
}

type dkContainer struct {
	ID     string `json:"Id"`
	Names  []string
	Image  string
	State  string
	Status string
	Labels map[string]string
	Ports  []struct {
		PrivatePort, PublicPort int
		Type                    string
	}
	Mounts []struct {
		Type, Name, Source, Destination string
		RW                              bool
	}
	NetworkSettings struct {
		Networks map[string]struct{ IPAddress string }
	}
}

func (d *dockerClient) containers() (l []dkContainer, err error) {
	err = d.call("GET", "/containers/json?all=1", nil, &l)
	return
}

func (k *dkContainer) name() string {
	if len(k.Names) > 0 {
		return strings.TrimPrefix(k.Names[0], "/")
	}
	return k.ID[:12]
}

// usersOf lists running containers that bind a path below mount.
func (d *dockerClient) usersOf(mount string) (out []string) {
	l, err := d.containers()
	if err != nil {
		return nil
	}
	for _, k := range l {
		if k.State != "running" && k.State != "paused" && k.State != "restarting" {
			continue
		}
		for _, m := range k.Mounts {
			if m.Source == mount || strings.HasPrefix(m.Source, mount+"/") {
				out = append(out, k.name())
				break
			}
		}
	}
	return
}

var reDocker = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
var reImage = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@-]{0,254}$`)

func (d *dockerClient) volumePath(name string) (string, error) {
	if !reDocker.MatchString(name) {
		return "", bad("invalid volume")
	}
	var v struct {
		Driver, Mountpoint string
		Options            map[string]string
	}
	if err := d.call("GET", "/volumes/"+name, nil, &v); err != nil {
		return "", err
	}
	if v.Driver != "local" || len(v.Options) > 0 || !filepath.IsAbs(v.Mountpoint) {
		return "", bad("only plain local volumes can be browsed")
	}
	return v.Mountpoint, nil
}

// ---- API ----

type containerView struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Image    string   `json:"image"`
	State    string   `json:"state"`
	Status   string   `json:"status"`
	Stack    string   `json:"stack"`
	Ports    []string `json:"ports"`
	Mounts   []string `json:"mounts"`
	Networks []string `json:"networks"`
}

func (c *Core) containerViews() ([]containerView, error) {
	l, err := c.docker.containers()
	if err != nil {
		return nil, err
	}
	out := []containerView{}
	for _, k := range l {
		v := containerView{ID: k.ID, Name: k.name(), Image: k.Image, State: k.State, Status: k.Status, Stack: k.Labels["com.docker.compose.project"], Ports: []string{}, Mounts: []string{}, Networks: []string{}}
		seen := map[string]bool{}
		for _, p := range k.Ports {
			s := fmt.Sprintf("%d/%s", p.PrivatePort, p.Type)
			if p.PublicPort != 0 {
				s = fmt.Sprintf("%d → %s", p.PublicPort, s)
			}
			if !seen[s] {
				seen[s] = true
				v.Ports = append(v.Ports, s)
			}
		}
		for _, m := range k.Mounts {
			src := m.Source
			if m.Type == "volume" {
				src = m.Name
			}
			v.Mounts = append(v.Mounts, src+" → "+m.Destination)
		}
		for n, e := range k.NetworkSettings.Networks {
			v.Networks = append(v.Networks, strings.TrimSpace(n+" "+e.IPAddress))
		}
		sort.Strings(v.Networks)
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (c *Core) dockerOverview(r *http.Request) (any, error) {
	if !c.docker.running() {
		_, err := os.Stat("/usr/bin/dockerd")
		return map[string]any{"running": false, "installed": err == nil, "compose": composeCmd() != nil}, nil
	}
	cs, err := c.containerViews()
	if err != nil {
		return nil, err
	}
	var images []struct {
		ID          string `json:"Id"`
		RepoTags    []string
		RepoDigests []string
		Size        int64
		Created     int64
	}
	var vols struct {
		Volumes []struct {
			Name, Driver, CreatedAt string
			Labels                  map[string]string
		}
	}
	var nets []struct {
		ID           string `json:"Id"`
		Name, Driver string
		IPAM         struct{ Config []struct{ Subnet string } }
	}
	var ver struct{ Version, APIVersion string }
	if err := errors.Join(
		c.docker.call("GET", "/images/json", nil, &images), c.docker.call("GET", "/volumes", nil, &vols),
		c.docker.call("GET", "/networks", nil, &nets), c.docker.call("GET", "/version", nil, &ver)); err != nil {
		return nil, err
	}
	imgs, vs, ns := []map[string]any{}, []map[string]any{}, []map[string]any{}
	for _, i := range images {
		tag := "<untagged>"
		if len(i.RepoTags) > 0 {
			tag = strings.Join(i.RepoTags, ", ")
		} else if len(i.RepoDigests) > 0 {
			tag = strings.Split(i.RepoDigests[0], "@")[0] + " (untagged)"
		}
		imgs = append(imgs, map[string]any{"id": i.ID, "tag": tag, "size": i.Size, "created": time.Unix(i.Created, 0)})
	}
	for _, v := range vols.Volumes {
		var by []string
		for _, k := range cs {
			for _, m := range k.Mounts {
				if strings.HasPrefix(m, v.Name+" → ") {
					by = append(by, k.Name)
				}
			}
		}
		vs = append(vs, map[string]any{"name": v.Name, "driver": v.Driver, "usedBy": by, "created": v.CreatedAt})
	}
	for _, n := range nets {
		sub := ""
		if len(n.IPAM.Config) > 0 {
			sub = n.IPAM.Config[0].Subnet
		}
		ns = append(ns, map[string]any{"id": n.ID, "name": n.Name, "driver": n.Driver, "subnet": sub, "builtin": n.Name == "bridge" || n.Name == "host" || n.Name == "none"})
	}
	return map[string]any{"running": true, "installed": true, "compose": composeCmd() != nil, "version": ver.Version,
		"containers": cs, "images": imgs, "volumes": vs, "networks": ns, "stacks": c.stacks(cs)}, nil
}

type usage struct {
	CPU float64 `json:"cpu"`
	Mem uint64  `json:"mem"`
}

func (c *Core) dockerStats(r *http.Request) (any, error) {
	l, err := c.docker.containers()
	if err != nil {
		return nil, err
	}
	out := map[string]usage{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	live := map[string]bool{}
	for _, k := range l {
		if k.State != "running" {
			continue
		}
		live[k.ID] = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var s struct {
				CPU struct {
					Usage struct {
						Total uint64 `json:"total_usage"`
					} `json:"cpu_usage"`
					System uint64  `json:"system_cpu_usage"`
					Online float64 `json:"online_cpus"`
				} `json:"cpu_stats"`
				Mem struct {
					Usage uint64
					Stats map[string]uint64
				} `json:"memory_stats"`
			}
			if c.docker.call("GET", "/containers/"+k.ID+"/stats?stream=false&one-shot=true", nil, &s) != nil {
				return
			}
			u := usage{Mem: s.Mem.Usage}
			if cache := s.Mem.Stats["inactive_file"]; cache < u.Mem {
				u.Mem -= cache
			}
			mu.Lock()
			defer mu.Unlock()
			c.docker.mu.Lock()
			defer c.docker.mu.Unlock()
			if p, ok := c.docker.prev[k.ID]; ok && s.CPU.System > p.system && s.CPU.Usage.Total >= p.total {
				u.CPU = float64(s.CPU.Usage.Total-p.total) / float64(s.CPU.System-p.system) * max(s.CPU.Online, 1) * 100
			}
			c.docker.prev[k.ID] = cpuSample{s.CPU.Usage.Total, s.CPU.System}
			out[k.ID] = u
		}()
	}
	wg.Wait()
	c.docker.mu.Lock()
	for id := range c.docker.prev {
		if !live[id] {
			delete(c.docker.prev, id)
		}
	}
	c.docker.mu.Unlock()
	return out, nil
}

var reCID = regexp.MustCompile(`^[a-f0-9]{12,64}$`)

func (c *Core) containerAction(r *http.Request) (any, error) {
	id, act := r.PathValue("id"), r.PathValue("action")
	if !reCID.MatchString(id) {
		return nil, bad("invalid container")
	}
	switch act {
	case "start", "stop", "restart", "pause", "unpause":
		ctx, cancel := context.WithTimeout(bg, 90*time.Second)
		defer cancel()
		res, err := c.docker.do(ctx, "POST", "/containers/"+id+"/"+act, nil)
		if err == nil {
			res.Body.Close()
		}
		return nil, err
	}
	return nil, bad("unknown action")
}

func (c *Core) containerRemove(r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !reCID.MatchString(id) {
		return nil, bad("invalid container")
	}
	// Named volumes are kept. Docker refuses to remove a running container.
	return nil, c.docker.call("DELETE", "/containers/"+id, nil, nil)
}

func (c *Core) containerLogs(r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !reCID.MatchString(id) {
		return nil, bad("invalid container")
	}
	var info struct{ Config struct{ Tty bool } }
	if err := c.docker.call("GET", "/containers/"+id+"/json", nil, &info); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res, err := c.docker.do(ctx, "GET", "/containers/"+id+"/logs?stdout=1&stderr=1&tail=300", nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body := io.LimitReader(res.Body, 2<<20)
	var b strings.Builder
	if info.Config.Tty {
		io.Copy(&b, body)
	} else {
		demux(&b, body)
	}
	return map[string]string{"text": strings.ToValidUTF8(b.String(), "")}, nil
}

// demux decodes Docker's framed log stream.
func demux(w io.Writer, r io.Reader) {
	h := make([]byte, 8)
	for {
		if _, err := io.ReadFull(r, h); err != nil {
			return
		}
		if _, err := io.CopyN(w, r, int64(binary.BigEndian.Uint32(h[4:]))); err != nil {
			return
		}
	}
}

func (c *Core) pullImage(ctx context.Context, j *Job, image string) error {
	name := image
	if !strings.Contains(image, "@") {
		if i := strings.LastIndex(image, ":"); i < 0 || strings.Contains(image[i:], "/") {
			name += ":latest"
		}
	}
	j.logf("Pulling %s", name)
	res, err := c.docker.do(ctx, "POST", "/images/create?fromImage="+url.QueryEscape(name), nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m struct {
			Status, ID, Error string
			ProgressDetail    struct{ Current, Total int64 }
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Error != "" {
			return errors.New(m.Error)
		}
		if m.ProgressDetail.Total == 0 && m.Status != "" {
			j.logf("%s %s", m.ID, m.Status)
		}
	}
	return sc.Err()
}

func (c *Core) pull(r *http.Request, in struct {
	Image string `json:"image"`
}) (any, error) {
	if !reImage.MatchString(in.Image) {
		return nil, bad("that is not a valid image name")
	}
	return c.jobs.start("docker", "Pull "+in.Image, true, []string{"image:" + in.Image}, func(ctx context.Context, j *Job) error {
		return c.pullImage(ctx, j, in.Image)
	})
}

type createReq struct {
	Name    string   `json:"name"`
	Image   string   `json:"image"`
	Restart string   `json:"restart"`
	Env     []string `json:"env"`
	Ports   []struct {
		Host      int    `json:"host"`
		Container int    `json:"container"`
		Proto     string `json:"proto"`
	} `json:"ports"`
	Mounts []struct {
		Share  string `json:"share"`
		Volume string `json:"volume"`
		Path   string `json:"path"`
		Target string `json:"target"`
		RO     bool   `json:"ro"`
	} `json:"mounts"`
}

// createContainer offers a deliberately small, unprivileged set of options.
func (c *Core) createContainer(r *http.Request, in createReq) (any, error) {
	if !reDocker.MatchString(in.Name) || !reImage.MatchString(in.Image) {
		return nil, bad("check the container name and image")
	}
	if in.Restart != "no" && in.Restart != "unless-stopped" && in.Restart != "always" {
		return nil, bad("choose a restart policy")
	}
	exposed, binds := map[string]struct{}{}, map[string][]map[string]string{}
	for _, p := range in.Ports {
		if p.Host < 1 || p.Host > 65535 || p.Container < 1 || p.Container > 65535 || p.Proto != "tcp" && p.Proto != "udp" {
			return nil, bad("check the port numbers")
		}
		k := fmt.Sprintf("%d/%s", p.Container, p.Proto)
		exposed[k] = struct{}{}
		binds[k] = append(binds[k], map[string]string{"HostPort": strconv.Itoa(p.Host)})
	}
	for _, e := range in.Env {
		if k, _, ok := strings.Cut(e, "="); !ok || k == "" || strings.ContainsRune(e, 0) {
			return nil, bad("environment lines must look like NAME=value")
		}
	}
	type mount struct {
		Type, Source, Target string
		ReadOnly             bool
	}
	ms := []mount{}
	s := c.st.get()
	for _, m := range in.Mounts {
		if !filepath.IsAbs(m.Target) || filepath.Clean(m.Target) == "/" {
			return nil, bad("the container path must be absolute")
		}
		if m.Volume != "" {
			if !reDocker.MatchString(m.Volume) {
				return nil, bad("invalid volume name")
			}
			ms = append(ms, mount{"volume", m.Volume, m.Target, m.RO})
			continue
		}
		p, err := c.localEnd(s, Endpoint{Share: m.Share, Path: m.Path}, true)
		if err != nil {
			return nil, err
		}
		ms = append(ms, mount{"bind", strings.TrimSuffix(p, "/"), m.Target, m.RO})
	}
	return c.jobs.start("docker", "Create "+in.Name, true, []string{"container:" + in.Name}, func(ctx context.Context, j *Job) error {
		if c.docker.call("GET", "/images/"+in.Image+"/json", nil, nil) != nil {
			if err := c.pullImage(ctx, j, in.Image); err != nil {
				return err
			}
		}
		var res struct {
			ID string `json:"Id"`
		}
		err := c.docker.call("POST", "/containers/create?name="+url.QueryEscape(in.Name), map[string]any{
			"Image": in.Image, "Env": in.Env, "ExposedPorts": exposed,
			"HostConfig": map[string]any{"PortBindings": binds, "Mounts": ms, "RestartPolicy": map[string]string{"Name": in.Restart}, "SecurityOpt": []string{"no-new-privileges"}},
		}, &res)
		if err != nil {
			return err
		}
		if err := c.docker.call("POST", "/containers/"+res.ID+"/start", nil, nil); err != nil {
			c.docker.call("DELETE", "/containers/"+res.ID, nil, nil)
			return err
		}
		j.logf("%s is running", in.Name)
		return nil
	})
}

// dockerDelete removes an image, volume or network. Docker refuses when in use.
func (c *Core) dockerDelete(r *http.Request) (any, error) {
	kind, id := r.PathValue("kind"), r.PathValue("id")
	switch kind {
	case "images":
		id = strings.TrimPrefix(id, "sha256:")
		if !reCID.MatchString(id) {
			return nil, bad("invalid image")
		}
	case "volumes", "networks":
		if !reDocker.MatchString(id) {
			return nil, bad("invalid name")
		}
	default:
		return nil, errNotFound
	}
	return nil, c.docker.call("DELETE", "/"+kind+"/"+id, nil, nil)
}

func (c *Core) dockerCreate(r *http.Request, in struct {
	Name string `json:"name"`
}) (any, error) {
	kind := r.PathValue("kind")
	if !reDocker.MatchString(in.Name) || kind != "volumes" && kind != "networks" {
		return nil, bad("invalid name")
	}
	return nil, c.docker.call("POST", "/"+kind+"/create", map[string]any{"Name": in.Name}, nil)
}

func (c *Core) pruneImages(r *http.Request) (any, error) {
	var res struct{ SpaceReclaimed int64 }
	err := c.docker.call("POST", "/images/prune", nil, &res)
	return map[string]int64{"freed": res.SpaceReclaimed}, err
}

// ---- compose stacks ----

var reStack = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func composeCmd() []string {
	if hasBin("docker") {
		for _, d := range []string{"/usr/libexec/docker/cli-plugins", "/usr/lib/docker/cli-plugins", "/usr/local/lib/docker/cli-plugins"} {
			if _, err := os.Stat(d + "/docker-compose"); err == nil {
				return []string{"docker", "compose"}
			}
		}
	}
	if hasBin("docker-compose") {
		return []string{"docker-compose"}
	}
	return nil
}

type stackView struct {
	Name    string `json:"name"`
	Managed bool   `json:"managed"` // the compose file is stored by xNas
	Running int    `json:"running"`
	Total   int    `json:"total"`
}

func (c *Core) stacks(cs []containerView) []stackView {
	m := map[string]*stackView{}
	files, _ := filepath.Glob(stateDir + "/stacks/*/compose.yaml")
	for _, f := range files {
		n := filepath.Base(filepath.Dir(f))
		m[n] = &stackView{Name: n, Managed: true}
	}
	for _, k := range cs {
		if k.Stack == "" {
			continue
		}
		if m[k.Stack] == nil {
			m[k.Stack] = &stackView{Name: k.Stack}
		}
		m[k.Stack].Total++
		if k.State == "running" {
			m[k.Stack].Running++
		}
	}
	out := []stackView{}
	for _, v := range m {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func stackFile(name string) (string, error) {
	if !reStack.MatchString(name) {
		return "", bad("use lowercase letters, digits, - or _ for the stack name")
	}
	return stateDir + "/stacks/" + name + "/compose.yaml", nil
}

func (c *Core) getStack(r *http.Request) (any, error) {
	f, err := stackFile(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return nil, errNotFound
	}
	return map[string]string{"compose": string(b)}, nil
}

func compose(ctx context.Context, o cmdOpts, name, file string, args ...string) error {
	cc := composeCmd()
	if cc == nil {
		return conflict("Docker Compose is not installed; run: apt install docker-compose")
	}
	full := append(append(cc[1:len(cc):len(cc)], "-p", name, "-f", file), args...)
	o.dir = filepath.Dir(file)
	_, err := runCmd(ctx, o, cc[0], full...)
	return err
}

// saveStack validates a compose file and only then replaces the stored version.
func (c *Core) saveStack(r *http.Request, in struct {
	Compose string `json:"compose"`
	Deploy  bool   `json:"deploy"`
	New     bool   `json:"new"`
}) (any, error) {
	name := r.PathValue("name")
	f, err := stackFile(name)
	if err != nil {
		return nil, err
	}
	if len(in.Compose) > 512<<10 {
		return nil, bad("the compose file is too large")
	}
	dir := filepath.Dir(f)
	_, serr := os.Stat(f)
	if in.New && serr == nil {
		return nil, conflict("a stack called %s already exists", name)
	}
	if c.jobs.busy("stack:" + name) {
		return nil, conflict("the stack is busy")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp := dir + "/.new.yaml"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, []byte(in.Compose), 0o600); err != nil {
		return nil, err
	}
	if err := compose(bg, cmdOpts{}, name, tmp, "config", "--quiet"); err != nil {
		os.Remove(tmp)
		if serr != nil {
			os.Remove(dir)
		}
		return nil, bad("%v", err)
	}
	if err := writeAtomic(f, []byte(in.Compose), 0o600); err != nil {
		return nil, err
	}
	if !in.Deploy {
		return nil, nil
	}
	return c.stackJob(name, "up")
}

func (c *Core) stackJob(name, op string) (*Job, error) {
	f, err := stackFile(name)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(f); err != nil {
		return nil, errNotFound
	}
	steps := map[string][][]string{
		"up": {{"up", "-d", "--remove-orphans"}}, "down": {{"down"}}, "stop": {{"stop"}}, "restart": {{"restart"}},
		"update": {{"pull"}, {"up", "-d", "--remove-orphans"}},
		"delete": {{"down"}},
	}[op]
	if steps == nil {
		return nil, bad("unknown action")
	}
	return c.jobs.start("docker", "Stack "+name+": "+op, op != "delete", []string{"stack:" + name}, func(ctx context.Context, j *Job) error {
		for _, a := range steps {
			if err := compose(ctx, cmdOpts{stream: j, timeout: time.Hour}, name, f, a...); err != nil {
				return err
			}
		}
		if op == "delete" { // named volumes are kept
			os.Remove(f)
			os.Remove(filepath.Dir(f))
		}
		return nil
	})
}

func (c *Core) stackAction(r *http.Request) (any, error) {
	return c.stackJob(r.PathValue("name"), r.PathValue("action"))
}
