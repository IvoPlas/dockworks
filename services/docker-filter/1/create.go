package main

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
)

// createContainer judges POST /containers/create. Everything a job container could use to reach the
// host, the VM or a platform service is checked here, on Docker's own decoded structure.
func (c *call) createContainer() Decision {
	var cr container.CreateRequest
	if ok, d := c.jsonBody(&cr); !ok {
		return d
	}
	cfg := c.e.cfg
	conf := cr.Config
	if conf == nil {
		conf = &container.Config{}
	}
	hc := cr.HostConfig
	if hc == nil {
		hc = &container.HostConfig{}
	}

	name := c.req.Query.Get("name")
	target := name
	fail := func(rule string) Decision { d := denied(rule); d.Target = target; return d }

	if name != "" {
		if !cfg.NameRE.MatchString(name) {
			return fail("create-name")
		}
		if c.e.platformName(name) {
			return fail("name-platform")
		}
	}
	if !cfg.ProjectRE.MatchString(conf.Labels[projectLabel]) {
		return fail("create-project")
	}
	if c.e.platformName(conf.Hostname) || c.e.platformName(conf.Domainname) {
		return fail("name-platform")
	}
	if rule := c.e.labelRule(conf.Labels); rule != "" {
		return fail(rule)
	}
	if rule := c.e.hostConfigRule(c, hc, false); rule != "" {
		return fail(rule)
	}
	if cr.NetworkingConfig != nil {
		for net, es := range cr.NetworkingConfig.EndpointsConfig {
			if !cfg.NetworkRE.MatchString(net) {
				return fail("net-endpoint")
			}
			if rule := c.e.endpointRule(es); rule != "" {
				return fail(rule)
			}
		}
	}
	d := allowed("container-create")
	d.Target = target
	d.NewBody, _ = json.Marshal(&cr)
	return d
}

// hostConfigRule returns the id of the first create rule the HostConfig breaks, or "".
// inspected is true for the HostConfig of an existing container as `inspect` reports it (Docker Desktop
// reports bind sources below /host_mnt).
func (e *Engine) hostConfigRule(c *call, hc *container.HostConfig, inspected bool) string {
	cfg := e.cfg
	jobRef := func(ref string) bool {
		if !validRef.MatchString(ref) {
			return false
		}
		_, rule := c.jobContainer(ref)
		return rule == ""
	}
	switch {
	case hc.Privileged:
		return "hc-privileged"
	case len(hc.CapAdd) > 0:
		return "hc-capadd"
	case len(hc.Devices) > 0 || len(hc.DeviceCgroupRules) > 0 || len(hc.DeviceRequests) > 0:
		return "hc-devices"
	case len(hc.Sysctls) > 0:
		return "hc-sysctls"
	case hc.CgroupParent != "" || hc.Cgroup != "" || (hc.CgroupnsMode != "" && hc.CgroupnsMode != "private"):
		return "hc-cgroup"
	case hc.PidMode != "":
		return "hc-pid"
	case hc.UTSMode != "":
		return "hc-uts"
	case hc.UsernsMode != "":
		return "hc-userns"
	case (hc.Runtime != "" && hc.Runtime != "runc") || (hc.Isolation != "" && hc.Isolation != "default"):
		return "hc-runtime"
	case hc.PublishAllPorts:
		return "hc-ports"
	case len(hc.Annotations) > 0 || hc.ContainerIDFile != "" || len(hc.StorageOpt) > 0:
		return "hc-misc"
	case hc.MaskedPaths != nil && len(hc.MaskedPaths) == 0, hc.ReadonlyPaths != nil && len(hc.ReadonlyPaths) == 0:
		return "hc-masked-paths"
	case hc.VolumeDriver != "" && hc.VolumeDriver != "local":
		return "hc-volume"
	case hc.LogConfig.Type != "" && hc.LogConfig.Type != "json-file" && hc.LogConfig.Type != "local":
		return "hc-log"
	}
	for _, so := range hc.SecurityOpt {
		if so != "no-new-privileges" && so != "no-new-privileges:true" && so != "no-new-privileges=true" {
			return "hc-security-opt"
		}
	}
	switch m := string(hc.IpcMode); {
	case m == "", m == "private", m == "shareable", m == "none":
	case strings.HasPrefix(m, "container:") && jobRef(strings.TrimPrefix(m, "container:")):
	default:
		return "hc-ipc"
	}
	switch m := string(hc.NetworkMode); {
	case m == "", m == "default", m == "bridge", m == "none", cfg.NetworkRE.MatchString(m):
	case strings.HasPrefix(m, "container:") && jobRef(strings.TrimPrefix(m, "container:")):
	default:
		return "hc-network-mode"
	}
	for _, v := range hc.VolumesFrom {
		if !jobRef(strings.SplitN(v, ":", 2)[0]) {
			return "hc-volumes-from"
		}
	}
	for _, l := range hc.Links {
		if !jobRef(strings.SplitN(l, ":", 2)[0]) {
			return "hc-links"
		}
	}
	for _, bindings := range hc.PortBindings {
		for _, b := range bindings {
			if !b.HostIP.IsValid() || !b.HostIP.IsLoopback() {
				return "hc-ports"
			}
		}
	}
	for _, b := range hc.Binds {
		parts := strings.Split(b, ":")
		if len(parts) == 1 {
			continue // anonymous volume at that target
		}
		if strings.HasPrefix(parts[0], "/") {
			if !e.bindPathOK(parts[0], inspected) {
				return "hc-bind"
			}
		} else if !e.volumeNameOK(parts[0]) {
			return "hc-volume"
		}
	}
	for _, m := range hc.Mounts {
		switch m.Type {
		case mount.TypeBind:
			if !e.bindPathOK(m.Source, inspected) {
				return "hc-bind"
			}
			if m.BindOptions != nil {
				switch m.BindOptions.Propagation {
				case "", mount.PropagationPrivate, mount.PropagationRPrivate:
				default:
					return "hc-mount-type"
				}
			}
		case mount.TypeVolume:
			if m.Source != "" && !e.volumeNameOK(m.Source) {
				return "hc-volume"
			}
			if m.VolumeOptions != nil && m.VolumeOptions.DriverConfig != nil {
				return "hc-mount-type"
			}
		case mount.TypeTmpfs:
		default:
			return "hc-mount-type"
		}
		if m.ClusterOptions != nil || m.ImageOptions != nil {
			return "hc-mount-type"
		}
	}
	return ""
}

func (e *Engine) volumeNameOK(n string) bool {
	return e.cfg.VolumeRE.MatchString(n) || anonymousVolume.MatchString(n)
}

// bindPathOK is the lexical host path rule: a clean absolute path that is one of the allowed files or lies
// in an allowed directory, compared by whole path segments (so /allowed-not is not below /allowed).
// Symbolic links inside the tree are not resolved here; agent-team#63 closes that route.
func (e *Engine) bindPathOK(p string, inspected bool) bool {
	if inspected {
		p = strings.TrimPrefix(p, "/host_mnt")
	}
	if !isCleanAbs(p) {
		return false
	}
	for _, f := range e.cfg.BindFiles {
		if p == f {
			return true
		}
	}
	for _, r := range e.cfg.BindRoots {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

func isCleanAbs(p string) bool {
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.ContainsAny(p, "\x00$`~\\\n\r") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return true
}

// ---------- Traefik labels ----------

// A job may publish its own containers through Traefik, but only as a job router with exactly
// Host(`<job name>.<dev domain>`). No other host, no priority, no TLS or certificate options, no
// Traefik internals (@internal, @file) and no other provider's middleware.
func (e *Engine) labelRule(labels map[string]string) string {
	cfg := e.cfg
	p := bodyOf(cfg.ProjectRE)
	name := `(?:` + p + `)(?:-[a-z0-9]+)*`
	type rule struct {
		key *regexp.Regexp
		val *regexp.Regexp
	}
	bools := regexp.MustCompile(`^(?:true|false)$`)
	names := regexp.MustCompile(`^` + name + `$`)
	list := regexp.MustCompile(`^` + name + `(?:,` + name + `)*$`)
	rules := []rule{
		{regexp.MustCompile(`^traefik\.enable$`), bools},
		{regexp.MustCompile(`^traefik\.docker\.allownonrunning$`), bools},
		{regexp.MustCompile(`^traefik\.docker\.network$`), cfg.NetworkRE},
		{regexp.MustCompile(`^traefik\.http\.routers\.` + name + `\.rule$`), cfg.HostRuleRE},
		{regexp.MustCompile(`^traefik\.http\.routers\.` + name + `\.service$`), names},
		{regexp.MustCompile(`^traefik\.http\.routers\.` + name + `\.middlewares$`), list},
		{regexp.MustCompile(`^traefik\.http\.services\.` + name + `\.loadbalancer\.server\.port$`), regexp.MustCompile(`^[0-9]{1,5}$`)},
		{regexp.MustCompile(`^traefik\.http\.middlewares\.` + name + `\.plugin\.sablier\.group$`), names},
		{regexp.MustCompile(`^traefik\.http\.middlewares\.` + name + `\.plugin\.sablier\.sablierurl$`), regexp.MustCompile(`^http://sablier:10000$`)},
		{regexp.MustCompile(`^traefik\.http\.middlewares\.` + name + `\.plugin\.sablier\.(?:sessionduration|dynamic\.refreshfrequency)$`), regexp.MustCompile(`^[0-9]{1,4}[smh]$`)},
		{regexp.MustCompile(`^traefik\.http\.middlewares\.` + name + `\.plugin\.sablier\.dynamic\.(?:displayname|theme|showdetails)$`), regexp.MustCompile(`^[A-Za-z0-9 ._-]{0,64}$`)},
	}
	for k, v := range labels {
		lk := strings.ToLower(k)
		if !strings.HasPrefix(lk, "traefik.") {
			continue
		}
		matched := false
		for _, r := range rules {
			if r.key.MatchString(lk) {
				matched = true
				if !r.val.MatchString(v) {
					return "label-traefik-value"
				}
				break
			}
		}
		if !matched {
			return "label-traefik-key"
		}
	}
	return ""
}
