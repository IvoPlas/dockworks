package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxBody = 1 << 20

// Server is the filter's HTTP front: it judges every request with the engine, logs one line per decision
// and forwards to the real Docker socket.
type Server struct {
	cfg   *Config
	eng   *Engine
	up    *DockerSocket
	proxy *httputil.ReverseProxy
	out   *log.Logger
}

func NewServer(cfg *Config, up *DockerSocket, out *log.Logger) *Server {
	s := &Server{cfg: cfg, eng: NewEngine(cfg, up), up: up, out: out}
	s.proxy = &httputil.ReverseProxy{
		Rewrite:       func(pr *httputil.ProxyRequest) {}, // the request is prepared in prepare()
		Transport:     up.Transport(),
		FlushInterval: -1, // logs, events and build output must stream
		ModifyResponse: func(resp *http.Response) error {
			d, ok := resp.Request.Context().Value(decisionKey{}).(Decision)
			switch {
			case ok && d.Track && resp.StatusCode == http.StatusCreated:
				s.trackExec(resp, d)
			case ok && d.Reduce && s.cfg.Mode == ModeEnforce && resp.StatusCode == http.StatusOK:
				return reduceInspect(resp)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			s.out.Printf("level=error msg=upstream client=%s error=%q", s.cfg.Client, err.Error())
			http.Error(w, `{"message":"docker-filter: upstream error"}`, http.StatusBadGateway)
		},
	}
	return s
}

type decisionKey struct{}

// trackExec remembers the id of an exec instance that the engine judged, so its start is judged later.
func (s *Server) trackExec(resp *http.Response, d Decision) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		return
	}
	var r struct {
		ID string `json:"Id"`
	}
	if json.Unmarshal(raw, &r) == nil && r.ID != "" {
		s.eng.execs.add(r.ID, d.Allow)
	}
}

var versionPrefix = regexp.MustCompile(`^/v1\.([0-9]{1,3})(/.*)?$`)

// canonical returns the API version prefix and the path without it, or the id of the rule that refuses the path.
func canonical(u *url.URL) (prefix, p, rule string) {
	p = u.Path
	if u.RawPath != "" || strings.ContainsAny(p, "\x00\\") || path.Clean(p) != p || !strings.HasPrefix(p, "/") {
		return "", "", "path-noncanonical"
	}
	if m := versionPrefix.FindStringSubmatch(p); m != nil {
		minor, _ := strconv.Atoi(m[1])
		if minor < 40 || minor > 57 || len(m[1]) != 2 {
			return "", "", "version-range"
		}
		prefix = "/v1." + m[1]
		p = m[2]
		if p == "" {
			p = "/"
		}
	}
	return prefix, p, ""
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_filter/health" {
		s.health(w, r)
		return
	}
	prefix, p, rule := canonical(r.URL)
	var body []byte
	bodyRead := false
	req := &Request{
		Method:  r.Method,
		Path:    p,
		Query:   r.URL.Query(),
		Upgrade: r.Header.Get("Upgrade") != "" || strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade"),
		Body: func() ([]byte, error) {
			if bodyRead {
				return body, nil
			}
			bodyRead = true
			b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			if err != nil {
				return nil, err
			}
			if len(b) > maxBody {
				return nil, errTooLarge
			}
			body = b
			return b, nil
		},
	}
	var d Decision
	if rule != "" {
		d = denied(rule)
		d.Route = "-"
	} else {
		d = s.eng.Decide(r.Context(), req)
	}
	s.logDecision(r, d, p)

	if !d.Allow && s.cfg.Mode == ModeEnforce {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, `{"message":"denied by docker-filter (rule %s)"}`+"\n", d.Rule)
		return
	}

	out := r.Clone(context.WithValue(r.Context(), decisionKey{}, d))
	out.URL.Scheme, out.URL.Host, out.Host = "http", "docker", "docker"
	out.RequestURI = ""
	if bodyRead {
		out.Body = io.NopCloser(bytes.NewReader(body))
		out.ContentLength = int64(len(body))
	}
	if s.cfg.Mode == ModeEnforce && d.Allow {
		// Docker gets the filter's own reading of the request: full ids and the re-encoded body.
		if d.NewPath != "" {
			out.URL.Path = prefix + d.NewPath
			out.URL.RawPath = ""
		}
		if d.NewBody != nil {
			out.Body = io.NopCloser(bytes.NewReader(d.NewBody))
			out.ContentLength = int64(len(d.NewBody))
			out.Header.Del("Content-Length")
		}
	}
	if d.Upgrade && req.Upgrade {
		s.hijack(w, out)
		return
	}
	s.proxy.ServeHTTP(w, out)
}

func (s *Server) logDecision(r *http.Request, d Decision, p string) {
	verdict := map[bool]map[string]string{
		true:  {ModeReport: "would_allow", ModeEnforce: "allow"},
		false: {ModeReport: "would_deny", ModeEnforce: "deny"},
	}[d.Allow][s.cfg.Mode]
	line := fmt.Sprintf("level=info msg=decision client=%s mode=%s decision=%s rule=%s method=%s route=%s",
		s.cfg.Client, s.cfg.Mode, verdict, d.Rule, r.Method, d.Route)
	if d.Target != "" {
		line += fmt.Sprintf(" target=%q", d.Target)
	}
	if !d.Allow {
		// The path of a refused request names the shape that needs a rule; the query string, body and headers never reach the log.
		line += fmt.Sprintf(" path=%q", clip(p, 160))
		if d.Detail != "" {
			line += fmt.Sprintf(" detail=%q", clip(d.Detail, 160))
		}
	}
	s.out.Print(line)
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	resp, err := s.up.client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		http.Error(w, "upstream down", http.StatusServiceUnavailable)
		return
	}
	resp.Body.Close()
	io.WriteString(w, "ok\n")
}

// hijack forwards a request that switches to a raw stream (attach, exec start, BuildKit session and gRPC).
// httputil.ReverseProxy would end the stream as soon as one side stops sending, which loses the output of
// `docker exec -i ... < dump`; here each direction ends on its own and the write side is closed.
func (s *Server) hijack(w http.ResponseWriter, out *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cannot hijack", http.StatusInternalServerError)
		return
	}
	var d net.Dialer
	up, err := d.DialContext(out.Context(), "unix", s.cfg.Upstream)
	if err != nil {
		http.Error(w, `{"message":"docker-filter: upstream error"}`, http.StatusBadGateway)
		return
	}
	defer up.Close()
	if err := out.Write(up); err != nil {
		http.Error(w, `{"message":"docker-filter: upstream error"}`, http.StatusBadGateway)
		return
	}
	upBuf := bufio.NewReader(up)
	resp, err := http.ReadResponse(upBuf, out)
	if err != nil {
		http.Error(w, `{"message":"docker-filter: upstream error"}`, http.StatusBadGateway)
		return
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		// Docker refused the upgrade (an error answer): pass it on as a normal response.
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
		return
	}
	client, clientBuf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	fmt.Fprintf(clientBuf, "HTTP/1.1 %s\r\n", resp.Status)
	resp.Header.Write(clientBuf)
	clientBuf.WriteString("\r\n")
	clientBuf.Flush()

	done := make(chan struct{}, 2)
	go func() { // client to Docker; end of input closes only the write side
		io.Copy(up, clientBuf.Reader)
		closeWrite(up)
		done <- struct{}{}
	}()
	go func() { // Docker to client; when Docker is done, everything is done
		io.Copy(client, upBuf)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	select { // the other direction ends with the client's own close; do not wait for it forever
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
}

// reduceInspect keeps only what `docker exec` needs of an inspect answer: no environment, mounts, labels or network data.
func reduceInspect(resp *http.Response) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	resp.Body.Close()
	if err != nil {
		return err
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	out := map[string]json.RawMessage{}
	for _, k := range []string{"Id", "Created", "Name", "State", "Path", "Args", "Platform"} {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	var cfg map[string]json.RawMessage
	if json.Unmarshal(in["Config"], &cfg) == nil {
		keep := map[string]json.RawMessage{}
		for _, k := range []string{"Tty", "OpenStdin", "AttachStdin", "AttachStdout", "AttachStderr"} {
			if v, ok := cfg[k]; ok {
				keep[k] = v
			}
		}
		out["Config"], _ = json.Marshal(keep)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
	return nil
}
