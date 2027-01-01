package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// Request is what the rules get to see of a request. Path is canonical and has no API version prefix.
type Request struct {
	Method  string
	Path    string
	Query   url.Values
	Upgrade bool                   // the client asked for a protocol upgrade (hijack)
	Body    func() ([]byte, error) // reads the JSON body, at most 1 MiB; only called by routes that need it
}

// Decision is the outcome for one request.
type Decision struct {
	Allow  bool
	Rule   string // see ruleDocs
	Route  string // the route pattern that matched ("-" if none)
	Target string // name of the container or network the decision is about, for the log

	// Enforce mode forwards the filter's own view of the request, so Docker and the filter can never read it differently.
	NewPath string // path with names replaced by full IDs ("" = unchanged)
	NewBody []byte // the re-encoded body (nil = unchanged)

	Upgrade bool // the route may switch to a raw stream (attach, exec start, build session); also set on a deny, so report mode forwards the stream correctly
	Reduce  bool // enforce mode cuts the answer down to id, name and state (inspect of a platform container)
	Track   bool // an exec create: remember the id in the response, with the verdict of this decision

	Detail string // body-invalid only: why the body did not decode (field names and types, never values)
}

func allowed(rule string) Decision { return Decision{Allow: true, Rule: rule} }

func denied(rule string) Decision {
	if _, ok := ruleDocs[rule]; !ok {
		rule = "undocumented:" + rule
	}
	return Decision{Rule: rule}
}

func (d Decision) documented() Decision {
	if _, ok := ruleDocs[d.Rule]; !ok {
		d.Rule = "undocumented:" + d.Rule
		d.Allow = false
	}
	return d
}

// Engine holds the rule table of one client.
type Engine struct {
	cfg    *Config
	up     Upstream
	execs  *execTracker
	routes []route
}

type route struct {
	pattern string
	method  []string
	re      *regexp.Regexp
	upgrade bool
	fn      func(*call) Decision
}

// call is one request being judged against one route.
type call struct {
	e     *Engine
	ctx   context.Context
	req   *Request
	m     []int // submatch indexes of the route pattern in req.Path
	route *route
}

func (c *call) group(i int) string { return c.req.Path[c.m[2*i]:c.m[2*i+1]] }

func (c *call) withID(i int, id string) string {
	return c.req.Path[:c.m[2*i]] + id + c.req.Path[c.m[2*i+1]:]
}

func (c *call) jsonBody(v any) (bool, Decision) {
	if c.req.Body == nil {
		return false, denied("body-invalid")
	}
	raw, err := c.req.Body()
	if errors.Is(err, errTooLarge) {
		return false, denied("body-too-large")
	}
	if err != nil {
		return false, denied("body-invalid")
	}
	if err := decodeStrict(raw, v); err != nil {
		d := denied("body-invalid")
		d.Detail = err.Error()
		return false, d
	}
	return true, Decision{}
}

var errTooLarge = errors.New("body too large")

// decodeStrict decodes into Docker's own structure. Unknown fields and trailing data are errors, so a
// request the filter could read differently from Docker (duplicate or differently cased keys, smuggled
// fields) never reaches the rules. The result is re-encoded before it is forwarded in enforce mode.
func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after the JSON document")
	}
	return nil
}

// execTracker remembers the exec instances created through this socket, with the verdict of their
// create. It is in memory on purpose: after a filter restart every old exec id is unknown and refused.
type execTracker struct {
	mu    sync.Mutex
	known map[string]bool
	order []string
}

func newExecTracker() *execTracker { return &execTracker{known: map[string]bool{}} }

func (t *execTracker) add(id string, allowed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.known[id]; !ok {
		t.order = append(t.order, id)
		if len(t.order) > 20000 {
			delete(t.known, t.order[0])
			t.order = t.order[1:]
		}
	}
	t.known[id] = allowed
}

func (t *execTracker) get(id string) (allowed, known bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	allowed, known = t.known[id]
	return
}

func NewEngine(cfg *Config, up Upstream) *Engine {
	e := &Engine{cfg: cfg, up: up, execs: newExecTracker()}
	e.routes = e.buildRoutes()
	return e
}

// Decide judges one request. It never forwards anything itself.
func (e *Engine) Decide(ctx context.Context, req *Request) Decision {
	for i := range e.routes {
		rt := &e.routes[i]
		if !methodIn(rt.method, req.Method) {
			continue
		}
		m := rt.re.FindStringSubmatchIndex(req.Path)
		if m == nil {
			continue
		}
		var d Decision
		if req.Upgrade && !rt.upgrade {
			d = denied("upgrade-unexpected")
		} else {
			d = rt.fn(&call{e: e, ctx: ctx, req: req, m: m, route: rt})
		}
		d.Route = rt.pattern
		d.Upgrade = rt.upgrade
		return d.documented()
	}
	d := denied("default-deny")
	d.Route = "-"
	return d
}

func methodIn(list []string, m string) bool {
	for _, x := range list {
		if x == m {
			return true
		}
	}
	return false
}

// ---------- lookups ----------

// jobContainer resolves a container reference. A job container is one with a compose project label
// that matches the job project pattern. The rule is "" when the container is a job container.
func (c *call) jobContainer(ref string) (*Container, string) {
	ct, err := c.e.up.InspectContainer(c.ctx, ref)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, "target-absent"
	case err != nil:
		return nil, "upstream-error"
	}
	if !c.e.cfg.ProjectRE.MatchString(ct.Project) {
		return ct, "target-platform"
	}
	return ct, ""
}

// jobTarget is the common case: a route on a job container, judged and (in enforce mode) rewritten to the full id.
// An absent container with a job-like name is passed through so that Docker answers 404 as it does today.
func (c *call) jobTarget(ref string, ok string) (*Container, Decision) {
	ct, rule := c.jobContainer(ref)
	switch rule {
	case "":
		d := allowed(ok)
		d.Target = ct.Name
		d.NewPath = c.withID(1, ct.ID)
		return ct, d
	case "target-absent":
		if c.e.cfg.NameRE.MatchString(ref) {
			return nil, allowed(ok)
		}
	}
	d := denied(rule)
	if ct != nil {
		d.Target = ct.Name
	}
	return ct, d
}

func (e *Engine) platformName(n string) bool {
	n = strings.ToLower(n)
	if e.cfg.PlatformRE.MatchString(n) {
		return true
	}
	// A name in the development domain is a route to a service: only a job's own host name is fine.
	if n == e.cfg.DevDomain {
		return true
	}
	if rest, ok := strings.CutSuffix(n, "."+e.cfg.DevDomain); ok {
		return !e.cfg.HostLabelRE.MatchString(rest)
	}
	return false
}

// ---------- filters in the query ----------

const projectLabel = "com.docker.compose.project"

func parseFilters(raw string) map[string][]string {
	out := map[string][]string{}
	if raw == "" {
		return out
	}
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &m) != nil {
		return out
	}
	for k, v := range m {
		var list []string
		if json.Unmarshal(v, &list) == nil {
			out[k] = list
			continue
		}
		var set map[string]bool
		if json.Unmarshal(v, &set) == nil {
			for s, on := range set {
				if on {
					out[k] = append(out[k], s)
				}
			}
		}
	}
	return out
}

// scoped reports whether the filters limit the answer to job objects: a project label filter whose
// value is a job project, or (when names is non-nil) only name filters that all match.
func (e *Engine) scoped(q url.Values, names *regexp.Regexp) bool {
	f := parseFilters(q.Get("filters"))
	for _, l := range f["label"] {
		if v, ok := strings.CutPrefix(l, projectLabel+"="); ok && e.cfg.ProjectRE.MatchString(v) {
			return true
		}
	}
	if names != nil && len(f["name"]) > 0 {
		for _, n := range f["name"] {
			if !names.MatchString(n) {
				return false
			}
		}
		return true
	}
	return false
}

// ---------- the rule table ----------

var (
	ref      = `([A-Za-z0-9][A-Za-z0-9_.-]*)`
	xid      = `([A-Za-z0-9]+)`
	anchored = func(s string) *regexp.Regexp { return regexp.MustCompile("^" + s + "$") }
)

func (e *Engine) buildRoutes() []route {
	get := []string{"GET", "HEAD"}
	post := []string{"POST"}
	del := []string{"DELETE"}
	R := func(pattern string, methods []string, expr string, upgrade bool, fn func(*call) Decision) route {
		return route{pattern: pattern, method: methods, re: anchored(expr), upgrade: upgrade, fn: fn}
	}
	fixed := func(rule string) func(*call) Decision {
		return func(*call) Decision { return allowed(rule) }
	}
	refuse := func(rule string) func(*call) Decision {
		return func(*call) Decision { return denied(rule) }
	}
	onJob := func(rule string) func(*call) Decision {
		return func(c *call) Decision { _, d := c.jobTarget(c.group(1), rule); return d }
	}

	return []route{
		// metadata
		R("/_ping", get, `/_ping`, false, fixed("meta-read")),
		R("/version", get, `/version`, false, fixed("meta-read")),
		R("/info", get, `/info`, false, fixed("meta-read")),
		R("/events", get, `/events`, false, func(c *call) Decision {
			if c.e.scoped(c.req.Query, nil) {
				return allowed("events-scope")
			}
			return denied("events-open")
		}),
		R("/distribution/{name}/json", get, `/distribution/([A-Za-z0-9][A-Za-z0-9_.:/@-]*)/json`, false, fixed("distribution")),
		R("/system/df", get, `/system/df`, false, refuse("system-df")),

		// containers: list, create, prune, commit
		R("/containers/json", get, `/containers/json`, false, func(c *call) Decision {
			if c.e.scoped(c.req.Query, nil) {
				return allowed("container-list")
			}
			return denied("container-list-open")
		}),
		R("/containers/create", post, `/containers/create`, false, (*call).createContainer),
		R("/containers/prune", post, `/containers/prune`, false, refuse("container-prune")),
		R("/commit", post, `/commit`, false, refuse("container-commit")),

		// containers: one container
		R("/containers/{ref}/json", get, `/containers/`+ref+`/json`, false, (*call).inspect),
		R("/containers/{ref}/logs", get, `/containers/`+ref+`/logs`, false, onJob("container-read")),
		R("/containers/{ref}/top", get, `/containers/`+ref+`/top`, false, onJob("container-read")),
		R("/containers/{ref}/stats", get, `/containers/`+ref+`/stats`, false, onJob("container-read")),
		R("/containers/{ref}/changes", get, `/containers/`+ref+`/changes`, false, onJob("container-read")),
		R("/containers/{ref}/wait", post, `/containers/`+ref+`/wait`, false, onJob("container-read")),
		R("/containers/{ref}/resize", post, `/containers/`+ref+`/resize`, false, onJob("container-read")),
		R("/containers/{ref}/attach/ws", get, `/containers/`+ref+`/attach/ws`, true, (*call).attach),
		R("/containers/{ref}/attach", post, `/containers/`+ref+`/attach`, true, (*call).attach),
		R("/containers/{ref}/start", post, `/containers/`+ref+`/start`, false, (*call).start),
		R("/containers/{ref}/stop", post, `/containers/`+ref+`/stop`, false, onJob("container-lifecycle")),
		R("/containers/{ref}/kill", post, `/containers/`+ref+`/kill`, false, onJob("container-lifecycle")),
		R("/containers/{ref}/pause", post, `/containers/`+ref+`/pause`, false, onJob("container-lifecycle")),
		R("/containers/{ref}/unpause", post, `/containers/`+ref+`/unpause`, false, onJob("container-lifecycle")),
		R("/containers/{ref}/restart", post, `/containers/`+ref+`/restart`, false, (*call).restart),
		R("/containers/{ref}/rename", post, `/containers/`+ref+`/rename`, false, (*call).rename),
		R("/containers/{ref}/update", post, `/containers/`+ref+`/update`, false, refuse("container-update")),
		R("/containers/{ref}/archive", []string{"GET", "HEAD", "PUT"}, `/containers/`+ref+`/archive`, false, refuse("container-archive")),
		R("/containers/{ref}/export", get, `/containers/`+ref+`/export`, false, refuse("container-archive")),
		R("/containers/{ref}", del, `/containers/`+ref, false, onJob("container-remove")),
		R("/containers/{ref}/exec", post, `/containers/`+ref+`/exec`, false, (*call).execCreate),

		// exec instances
		R("/exec/{id}/start", post, `/exec/`+xid+`/start`, true, (*call).execStart),
		R("/exec/{id}/resize", post, `/exec/`+xid+`/resize`, false, (*call).execKnown),
		R("/exec/{id}/json", get, `/exec/`+xid+`/json`, false, (*call).execKnown),

		// networks
		R("/networks", get, `/networks`, false, func(c *call) Decision {
			if c.e.scoped(c.req.Query, c.e.cfg.NetworkRE) {
				return allowed("network-list")
			}
			return denied("network-list-open")
		}),
		R("/networks/create", post, `/networks/create`, false, (*call).networkCreate),
		R("/networks/prune", post, `/networks/prune`, false, refuse("network-prune")),
		R("/networks/{ref}/connect", post, `/networks/`+ref+`/connect`, false, (*call).networkConnect),
		R("/networks/{ref}/disconnect", post, `/networks/`+ref+`/disconnect`, false, (*call).networkConnect),
		R("/networks/{ref}", get, `/networks/`+ref, false, func(c *call) Decision { return c.jobNetwork("network-read") }),
		R("/networks/{ref}", del, `/networks/`+ref, false, func(c *call) Decision { return c.jobNetwork("network-remove") }),

		// volumes
		R("/volumes", get, `/volumes`, false, func(c *call) Decision {
			if c.e.scoped(c.req.Query, c.e.cfg.VolumeRE) {
				return allowed("volume-list")
			}
			return denied("volume-list-open")
		}),
		R("/volumes/create", post, `/volumes/create`, false, (*call).volumeCreate),
		R("/volumes/prune", post, `/volumes/prune`, false, refuse("volume-prune")),
		R("/volumes/{name}", get, `/volumes/`+ref, false, func(c *call) Decision { return c.jobVolume("volume-read") }),
		R("/volumes/{name}", del, `/volumes/`+ref, false, func(c *call) Decision { return c.jobVolume("volume-remove") }),

		// images
		R("/images/json", get, `/images/json`, false, fixed("image-read")),
		R("/images/create", post, `/images/create`, false, func(c *call) Decision {
			q := c.req.Query
			if q.Get("fromImage") == "" || q.Get("fromSrc") != "" || q.Get("changes") != "" {
				return denied("image-pull-src")
			}
			return allowed("image-pull")
		}),
		R("/images/{name}/json", get, `/images/([A-Za-z0-9][A-Za-z0-9_.:/@-]*)/json`, false, fixed("image-read")),
		R("/images/{name}/history", get, `/images/([A-Za-z0-9][A-Za-z0-9_.:/@-]*)/history`, false, fixed("image-read")),
		R("/images/{name}/tag", post, `/images/([A-Za-z0-9][A-Za-z0-9_.:/@-]*)/tag`, false, fixed("image-tag")),
		R("/images/{name}", del, `/images/([A-Za-z0-9][A-Za-z0-9_.:/@-]*)`, false, fixed("image-remove")),
		R("/images/write", []string{"GET", "POST"}, `/images/(?:load|get|search|prune|[A-Za-z0-9][A-Za-z0-9_.:/@-]*/(?:push|get))`, false, refuse("image-write")),

		// build: the BuildKit session and gRPC streams are opaque after the upgrade
		R("/build", post, `/build`, false, func(c *call) Decision {
			q := c.req.Query
			switch q.Get("networkmode") {
			case "", "default", "bridge", "none":
			default:
				return denied("build-rules")
			}
			if q.Get("remote") != "" || q.Get("cgroupparent") != "" {
				return denied("build-rules")
			}
			return allowed("build")
		}),
		R("/session", post, `/session`, true, fixed("build-session")),
		R("/grpc", post, `/grpc`, true, fixed("build-session")),
		R("/build/control", post, `/build/(?:prune|cancel)`, false, refuse("build-control")),

		// what Docker has besides containers: never needed by a job
		R("/swarm", []string{"GET", "POST", "PUT", "DELETE"},
			`/(?:swarm|services|nodes|tasks|secrets|configs|plugins|auth)(?:/.*)?`, false, refuse("deny-swarm")),
	}
}
