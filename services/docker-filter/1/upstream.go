package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
)

// ErrNotFound is returned when the daemon has no such object.
var ErrNotFound = errors.New("not found")

// Container is what the rules need to know about an existing container.
type Container struct {
	ID         string
	Name       string // without the leading slash
	Project    string // compose project label, "" when absent
	Labels     map[string]string
	HostConfig container.HostConfig
	Names      []string // every name and network alias the container answers to
}

// Network is what the rules need to know about an existing network.
type Network struct {
	ID   string
	Name string
}

// Upstream is the filter's view of the real Docker daemon. The rules only ever ask it about the
// objects a request names; nothing in a request body is ever resolved by the job's own words.
type Upstream interface {
	InspectContainer(ctx context.Context, ref string) (*Container, error)
	InspectNetwork(ctx context.Context, ref string) (*Network, error)
}

// DockerSocket talks to the daemon over its unix socket.
type DockerSocket struct {
	client *http.Client
}

func NewDockerSocket(path string) *DockerSocket {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
		DisableCompression: true,
		MaxIdleConns:       16,
		IdleConnTimeout:    30 * time.Second,
	}
	return &DockerSocket{client: &http.Client{Transport: tr, Timeout: 15 * time.Second}}
}

// Transport is also used by the reverse proxy, so both share one dialer.
func (d *DockerSocket) Transport() http.RoundTripper { return d.client.Transport }

func (d *DockerSocket) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("docker answered %d for %s", resp.StatusCode, path)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
}

type inspectDoc struct {
	ID     string `json:"Id"`
	Name   string
	Config struct {
		Hostname string
		Labels   map[string]string
	}
	HostConfig      container.HostConfig
	NetworkSettings struct {
		Networks map[string]struct{ Aliases []string }
	}
}

func (d *DockerSocket) toContainer(doc *inspectDoc) *Container {
	c := &Container{
		ID:         doc.ID,
		Name:       strings.TrimPrefix(doc.Name, "/"),
		Labels:     doc.Config.Labels,
		HostConfig: doc.HostConfig,
	}
	c.Project = c.Labels["com.docker.compose.project"]
	c.Names = append(c.Names, c.Name)
	for _, n := range doc.NetworkSettings.Networks {
		c.Names = append(c.Names, n.Aliases...)
	}
	return c
}

func (d *DockerSocket) InspectContainer(ctx context.Context, ref string) (*Container, error) {
	var doc inspectDoc
	if err := d.get(ctx, "/containers/"+url.PathEscape(ref)+"/json", &doc); err != nil {
		return nil, err
	}
	return d.toContainer(&doc), nil
}

func (d *DockerSocket) InspectNetwork(ctx context.Context, ref string) (*Network, error) {
	var doc struct {
		ID   string `json:"Id"`
		Name string
	}
	if err := d.get(ctx, "/networks/"+url.PathEscape(ref), &doc); err != nil {
		return nil, err
	}
	return &Network{ID: doc.ID, Name: doc.Name}, nil
}
