package main

import (
	"fmt"
	"regexp"
	"strings"
)

// Modes. In report mode every request is forwarded untouched and the decision is only logged
// (would_allow / would_deny). In enforce mode a deny is refused with 403 and an allowed request
// is forwarded in the filter's own re-encoded form (see proxy.go).
const (
	ModeReport  = "report"
	ModeEnforce = "enforce"
)

// Config is the rule set of one client (one filter socket). Everything that is specific to a
// deployment (the project naming, the allowed host paths, the development domain) comes from the
// environment, so the rule table itself holds no host names or paths.
type Config struct {
	Client       string // label in the log, e.g. "zaken" or "regie"
	Mode         string
	Listen       string // the filter's own socket (in a named volume)
	Upstream     string // the real Docker socket
	ProjectRE    *regexp.Regexp
	NetworkRE    *regexp.Regexp // networks a job may create, join and remove
	VolumeRE     *regexp.Regexp
	NameRE       *regexp.Regexp // container names a job may create or rename to
	BindRoots    []string       // host directories a job may bind mount (the directory and everything below it)
	BindFiles    []string       // single host files a job may bind mount
	DevDomain    string         // Traefik hosts must be zaken-*.<DevDomain>
	HostRuleRE   *regexp.Regexp
	HostLabelRE  *regexp.Regexp // the one label a job host name may have below DevDomain
	PlatformRE   *regexp.Regexp // names a job must never take (container name, alias, hostname); names under DevDomain are checked separately
	RestartAllow *regexp.Regexp // containers a job may restart although they are not job containers
	ConnectRE    *regexp.Regexp // platform containers a job may connect to a job network
	ExecExact    []ExecExact    // the only exec a job may run in a platform container
}

// ExecExact allows one exact command in one platform container.
type ExecExact struct {
	Container *regexp.Regexp
	Argv      []*regexp.Regexp // Cmd must have exactly this many elements, each matching
}

func bodyOf(re *regexp.Regexp) string {
	s := re.String()
	s = strings.TrimPrefix(s, "^")
	return strings.TrimSuffix(s, "$")
}

// ConfigFromEnv reads the configuration. Unknown or malformed values are an error: a filter that
// silently falls back to a looser rule is worse than one that does not start.
func ConfigFromEnv(get func(string) string) (*Config, error) {
	def := func(key, fallback string) string {
		if v := get(key); v != "" {
			return v
		}
		return fallback
	}
	c := &Config{
		Client:   def("FILTER_CLIENT", "default"),
		Mode:     def("FILTER_MODE", ModeReport),
		Listen:   def("FILTER_LISTEN", "/run/docker-filter/docker.sock"),
		Upstream: def("FILTER_UPSTREAM", "/var/run/docker.sock"),
	}
	if c.Mode != ModeReport && c.Mode != ModeEnforce {
		return nil, fmt.Errorf("FILTER_MODE must be %q or %q, got %q", ModeReport, ModeEnforce, c.Mode)
	}
	if !regexp.MustCompile(`^[a-z0-9-]{1,32}$`).MatchString(c.Client) {
		return nil, fmt.Errorf("FILTER_CLIENT %q is not a simple label", c.Client)
	}
	proj, err := regexp.Compile(def("FILTER_PROJECT_RE", `^zaken(-[a-z0-9]+)?$`))
	if err != nil {
		return nil, fmt.Errorf("FILTER_PROJECT_RE: %w", err)
	}
	if !strings.HasPrefix(proj.String(), "^") || !strings.HasSuffix(proj.String(), "$") {
		return nil, fmt.Errorf("FILTER_PROJECT_RE must be anchored (^...$)")
	}
	c.ProjectRE = proj
	p := bodyOf(proj)
	c.NetworkRE = regexp.MustCompile(`^(?:` + p + `)(?:_[a-z0-9_.-]+)?$`)
	c.VolumeRE = regexp.MustCompile(`^(?:` + p + `)_[A-Za-z0-9_.-]+$`)
	c.NameRE = regexp.MustCompile(`^(?:[0-9a-f]{12}_)?(?:` + p + `)-[a-z0-9_.-]+$`)

	c.DevDomain = def("FILTER_DEV_DOMAIN", "dev.example.test")
	if !regexp.MustCompile(`^[a-z0-9.-]+$`).MatchString(c.DevDomain) {
		return nil, fmt.Errorf("FILTER_DEV_DOMAIN %q is not a domain", c.DevDomain)
	}
	c.HostLabelRE = regexp.MustCompile("^(?:" + p + ")(?:-[a-z0-9]+)*$")
	c.HostRuleRE = regexp.MustCompile("^Host\\(`(?:" + p + ")(?:-[a-z0-9]+)*\\." + regexp.QuoteMeta(c.DevDomain) + "`\\)$")

	for _, key := range []string{"FILTER_BIND_ROOTS", "FILTER_BIND_FILES"} {
		for _, v := range splitList(get(key)) {
			if !isCleanAbs(v) {
				return nil, fmt.Errorf("%s: %q is not a clean absolute path", key, v)
			}
			if key == "FILTER_BIND_ROOTS" {
				c.BindRoots = append(c.BindRoots, v)
			} else {
				c.BindFiles = append(c.BindFiles, v)
			}
		}
	}
	// Names only the platform may use. A job container must not look like Traefik, the forge or the tunnel.
	if c.PlatformRE, err = regexp.Compile(def("FILTER_PLATFORM_RE", `^(?:dockworks[_-].*|cloudflared|sablier|(?:traefik|redis|rabbitmq|mailpit|mysql|rustfs|forgejo)_[0-9][0-9-]*)$`)); err != nil {
		return nil, fmt.Errorf("FILTER_PLATFORM_RE: %w", err)
	}
	if c.RestartAllow, err = regexp.Compile(def("FILTER_RESTART_RE", `^dockworks_cloudflared$`)); err != nil {
		return nil, fmt.Errorf("FILTER_RESTART_RE: %w", err)
	}
	if c.ConnectRE, err = regexp.Compile(def("FILTER_CONNECT_RE", `^dockworks_(?:traefik_[0-9-]+|redis_[0-9]+|rabbitmq_[0-9]+|mailpit_[0-9-]+)$`)); err != nil {
		return nil, fmt.Errorf("FILTER_CONNECT_RE: %w", err)
	}
	c.ExecExact = []ExecExact{{
		Container: regexp.MustCompile(`^dockworks_rabbitmq_[0-9]+$`),
		Argv: []*regexp.Regexp{
			regexp.MustCompile(`^rabbitmqctl$`),
			regexp.MustCompile(`^delete_vhost$`),
			regexp.MustCompile(`^(?:` + p + `)$`),
		},
	}}
	return c, nil
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
