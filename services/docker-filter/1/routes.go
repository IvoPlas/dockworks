package main

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
)

// ---------- container lifecycle ----------

// A job container may only start, attach or get an exec when its HostConfig would pass the create
// rules. That closes containers that were created outside the filter.
func (c *call) hostConfigOK(ct *Container) bool {
	return c.e.hostConfigRule(c, &ct.HostConfig, true) == ""
}

func (c *call) start() Decision  { return c.withHostConfig("container-start") }
func (c *call) attach() Decision { return c.withHostConfig("container-attach") }

func (c *call) withHostConfig(rule string) Decision {
	ct, d := c.jobTarget(c.group(1), rule)
	if ct != nil && d.Allow && !c.hostConfigOK(ct) {
		x := denied("target-hostconfig")
		x.Target = ct.Name
		return x
	}
	return d
}

func (c *call) restart() Decision {
	ct, rule := c.jobContainer(c.group(1))
	if rule == "target-platform" && c.e.cfg.RestartAllow.MatchString(ct.Name) {
		d := allowed("container-restart-platform")
		d.Target, d.NewPath = ct.Name, c.withID(1, ct.ID)
		return d
	}
	return c.withHostConfig("container-restart")
}

func (c *call) rename() Decision {
	name := c.req.Query.Get("name")
	if !c.e.cfg.NameRE.MatchString(name) || c.e.platformName(name) {
		return denied("container-rename-name")
	}
	_, d := c.jobTarget(c.group(1), "container-rename")
	return d
}

// inspect is the read of one container. The docker CLI inspects a container before it execs in it, so the one
// platform container a job may exec in can be inspected too; in enforce mode the answer is cut down to what
// the CLI needs (no environment, mounts or labels).
func (c *call) inspect() Decision {
	ct, rule := c.jobContainer(c.group(1))
	if rule == "target-platform" && c.execTarget(ct.Name) {
		d := allowed("container-read-platform")
		d.Target, d.NewPath, d.Reduce = ct.Name, c.withID(1, ct.ID), true
		return d
	}
	_, d := c.jobTarget(c.group(1), "container-read")
	return d
}

func (c *call) execTarget(name string) bool {
	for _, rule := range c.e.cfg.ExecExact {
		if rule.Container.MatchString(name) {
			return true
		}
	}
	return false
}

// ---------- exec ----------

func (c *call) execCreate() Decision {
	// The docker CLI and compose also send a legacy "Detach" field that the daemon ignores: accept it, forward without it.
	var wire struct {
		container.ExecCreateRequest
		Detach bool
	}
	if ok, d := c.jsonBody(&wire); !ok {
		d.Track = true // the daemon may still create it: its start must be judged as denied
		return d
	}
	body := wire.ExecCreateRequest
	ct, rule := c.jobContainer(c.group(1))
	var d Decision
	switch {
	case rule == "target-absent" || rule == "upstream-error":
		d = denied(rule)
	case body.Privileged:
		d = denied("exec-privileged")
	case rule == "" && !c.hostConfigOK(ct):
		d = denied("target-hostconfig")
	case rule == "":
		d = allowed("exec-job")
	case c.execExact(ct, &body):
		d = allowed("exec-platform")
	default:
		d = denied("exec-platform-cmd")
	}
	if ct != nil {
		d.Target = ct.Name
		d.NewPath = c.withID(1, ct.ID)
	}
	if d.Allow {
		d.NewBody, _ = json.Marshal(&body)
	}
	d.Track = true
	return d
}

func (c *call) execExact(ct *Container, body *container.ExecCreateRequest) bool {
	if body.User != "" || len(body.Env) > 0 || body.WorkingDir != "" || body.Privileged {
		return false
	}
	for _, rule := range c.e.cfg.ExecExact {
		if !rule.Container.MatchString(ct.Name) || len(body.Cmd) != len(rule.Argv) {
			continue
		}
		match := true
		for i, re := range rule.Argv {
			if !re.MatchString(body.Cmd[i]) {
				match = false
			}
		}
		if match {
			return true
		}
	}
	return false
}

func (c *call) execKnown() Decision {
	allowedNow, known := c.e.execs.get(c.group(1))
	switch {
	case !known:
		return denied("exec-unknown")
	case !allowedNow:
		return denied("exec-denied")
	}
	return allowed("exec-resize")
}

func (c *call) execStart() Decision {
	var body container.ExecStartRequest
	if ok, d := c.jsonBody(&body); !ok {
		return d
	}
	allowedNow, known := c.e.execs.get(c.group(1))
	switch {
	case !known:
		return denied("exec-unknown")
	case !allowedNow:
		return denied("exec-denied")
	}
	d := allowed("exec-start")
	d.NewBody, _ = json.Marshal(&body)
	return d
}

// ---------- networks ----------

func (c *call) jobNetwork(rule string) Decision {
	ref := c.group(1)
	n, err := c.e.up.InspectNetwork(c.ctx, ref)
	switch {
	case errors.Is(err, ErrNotFound):
		if c.e.cfg.NetworkRE.MatchString(ref) {
			return allowed(rule) // Docker answers 404
		}
		return denied("network-platform")
	case err != nil:
		return denied("upstream-error")
	case !c.e.cfg.NetworkRE.MatchString(n.Name):
		d := denied("network-platform")
		d.Target = n.Name
		return d
	}
	d := allowed(rule)
	d.Target, d.NewPath = n.Name, c.withID(1, n.ID)
	return d
}

func (c *call) networkCreate() Decision {
	var body network.CreateRequest
	if ok, d := c.jsonBody(&body); !ok {
		return d
	}
	bad := !c.e.cfg.NetworkRE.MatchString(body.Name) ||
		(body.Driver != "" && body.Driver != "bridge") ||
		(body.Scope != "" && body.Scope != "local") ||
		len(body.Options) > 0 || body.ConfigFrom != nil || body.ConfigOnly || body.Ingress ||
		(body.IPAM != nil && ((body.IPAM.Driver != "" && body.IPAM.Driver != "default") || len(body.IPAM.Options) > 0))
	if bad {
		d := denied("network-create-rules")
		d.Target = body.Name
		return d
	}
	d := allowed("network-create")
	d.Target = body.Name
	d.NewBody, _ = json.Marshal(&body)
	return d
}

// networkConnect handles connect and disconnect: the network must be a job network and the container
// either a job container or one of the few shared platform services that sit on every job network.
func (c *call) networkConnect() Decision {
	connect := strings.HasSuffix(c.route.pattern, "/connect")
	var containerRef string
	var endpoint *network.EndpointSettings
	var reencode func(id string) []byte
	if connect {
		var body network.ConnectRequest
		if ok, d := c.jsonBody(&body); !ok {
			return d
		}
		containerRef, endpoint = body.Container, body.EndpointConfig
		reencode = func(id string) []byte { body.Container = id; b, _ := json.Marshal(&body); return b }
	} else {
		var body network.DisconnectRequest
		if ok, d := c.jsonBody(&body); !ok {
			return d
		}
		containerRef = body.Container
		reencode = func(id string) []byte { body.Container = id; b, _ := json.Marshal(&body); return b }
	}
	nd := c.jobNetwork("network-connect")
	if !nd.Allow {
		return nd
	}
	if !connect {
		nd.Rule = "network-disconnect"
	}
	if !validRef.MatchString(containerRef) {
		return denied("network-connect-rules")
	}
	ct, rule := c.jobContainer(containerRef)
	switch {
	case rule == "" && connect && c.e.endpointRule(endpoint) != "":
		return denied("network-connect-rules")
	case rule == "":
	case rule == "target-platform" && c.e.cfg.ConnectRE.MatchString(ct.Name):
	case rule == "target-absent" || rule == "upstream-error":
		return denied(rule)
	default:
		d := denied("network-connect-rules")
		d.Target = ct.Name
		return d
	}
	nd.NewBody = reencode(ct.ID)
	return nd
}

var validRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// endpointRule checks the endpoint settings of a job container that joins a network. A fixed address,
// MAC address, driver option or link is never needed by a job; an alias must not be a platform name.
func (e *Engine) endpointRule(es *network.EndpointSettings) string {
	if es == nil {
		return ""
	}
	if ip := es.IPAMConfig; ip != nil && (ip.IPv4Address.IsValid() || ip.IPv6Address.IsValid() || len(ip.LinkLocalIPs) > 0) {
		return "net-endpoint"
	}
	if len(es.DriverOpts) > 0 || len(es.Links) > 0 || es.MacAddress.String() != "" {
		return "net-endpoint"
	}
	for _, a := range es.Aliases {
		if e.platformName(a) {
			return "name-platform"
		}
	}
	return ""
}

// ---------- volumes ----------

var anonymousVolume = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (c *call) jobVolume(rule string) Decision {
	name := c.group(1)
	if c.e.cfg.VolumeRE.MatchString(name) || anonymousVolume.MatchString(name) {
		d := allowed(rule)
		d.Target = name
		return d
	}
	return denied("volume-other")
}

func (c *call) volumeCreate() Decision {
	var body volume.CreateRequest
	if ok, d := c.jsonBody(&body); !ok {
		return d
	}
	if (body.Name != "" && !c.e.cfg.VolumeRE.MatchString(body.Name)) ||
		(body.Driver != "" && body.Driver != "local") || len(body.DriverOpts) > 0 || body.ClusterVolumeSpec != nil {
		d := denied("volume-create-rules")
		d.Target = body.Name
		return d
	}
	d := allowed("volume-create")
	d.Target = body.Name
	d.NewBody, _ = json.Marshal(&body)
	return d
}
