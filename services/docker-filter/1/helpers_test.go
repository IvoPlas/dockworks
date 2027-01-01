package main

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/api/types/container"
)

// fakeDocker is the daemon as the rules see it: a handful of containers and networks.
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]*Container // by name
	networks   map[string]*Network   // by name
	down       bool
}

func (f *fakeDocker) InspectContainer(_ context.Context, ref string) (*Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, context.DeadlineExceeded
	}
	for _, c := range f.containers {
		if c.Name == ref || c.ID == ref || strings.HasPrefix(c.ID, ref) && len(ref) >= 12 {
			cp := *c
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (f *fakeDocker) InspectNetwork(_ context.Context, ref string) (*Network, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, context.DeadlineExceeded
	}
	for _, n := range f.networks {
		if n.Name == ref || n.ID == ref {
			cp := *n
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func hexID(c byte) string { return strings.Repeat(string(c), 64) }

func goodHostConfig() container.HostConfig {
	return container.HostConfig{
		NetworkMode:   "zaken-acc",
		IpcMode:       "private",
		CgroupnsMode:  "private",
		Runtime:       "runc",
		LogConfig:     container.LogConfig{Type: "local"},
		Binds:         []string{"/Users/dev/Zaken/project/acc/etc:/etc/app:rw", "zaken-acc_certificates:/etc/certs:rw"},
		MaskedPaths:   []string{"/proc/kcore"},
		ReadonlyPaths: []string{"/proc/bus"},
	}
}

func newFake() *fakeDocker {
	f := &fakeDocker{containers: map[string]*Container{}, networks: map[string]*Network{}}
	job := func(name string, id byte) *Container {
		c := &Container{ID: hexID(id), Name: name, Project: "zaken-acc", HostConfig: goodHostConfig(),
			Labels: map[string]string{projectLabel: "zaken-acc"}}
		f.containers[name] = c
		return c
	}
	job("zaken-acc-database-1", 'a')
	bad := job("zaken-acc-bad-1", 'b')
	bad.HostConfig.Binds = []string{"/Users/dev:/home:rw"}
	job("zaken-dev-perl-api-1", 'c')
	for i, n := range []string{"dockworks_traefik_3-8", "dockworks_forgejo_15", "dockworks_cloudflared", "dockworks_rabbitmq_3",
		"dockworks_redis_6", "dockworks_mysql_8", "dockworks_mailpit_1-21", "dockworks_sablier", "other-app-1"} {
		project := ""
		if n == "other-app-1" {
			project = "other"
		}
		f.containers[n] = &Container{ID: hexID('1' + byte(i)), Name: n, Project: project, Labels: map[string]string{}}
	}
	for i, n := range []string{"zaken-acc", "zaken-dev", "zaken-acc_default", "dockworks-network", "bridge"} {
		f.networks[n] = &Network{ID: hexID('n' + byte(i)), Name: n}
	}
	return f
}

func testConfig(t testing.TB, mode string) *Config {
	env := map[string]string{
		"FILTER_CLIENT":     "test",
		"FILTER_MODE":       mode,
		"FILTER_DEV_DOMAIN": "dev.example.test",
		"FILTER_BIND_ROOTS": "/Users/dev/Zaken/project,/Users/dev/Zaken/stories/basis",
		"FILTER_BIND_FILES": "/Users/dev/mkcert/rootCA.pem",
	}
	cfg, err := ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newTestEngine(t testing.TB) (*Engine, *fakeDocker) {
	f := newFake()
	return NewEngine(testConfig(t, ModeReport), f), f
}

// request builds a Request the way the server does. body may be a string (raw JSON) or any value (encoded).
func request(method, rawURL string, body any) *Request {
	u, err := url.Parse(rawURL)
	if err != nil {
		panic(err)
	}
	_, p, rule := canonical(u)
	if rule != "" {
		panic("test path is not canonical: " + rawURL)
	}
	var raw []byte
	switch b := body.(type) {
	case nil:
	case string:
		raw = []byte(b)
	default:
		raw, _ = json.Marshal(b)
	}
	return &Request{Method: method, Path: p, Query: u.Query(), Body: func() ([]byte, error) { return raw, nil }}
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

func parseRequestURI(raw string) (*url.URL, error) { return url.ParseRequestURI(raw) }
