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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// daemon is a stand-in for Docker on a unix socket: it answers the inspect calls the rules make, records every
// request it receives from the filter's forwarder (as opposed to the engine's own lookups), and can hijack.
type daemon struct {
	t       *testing.T
	sock    string
	fake    *fakeDocker
	mu      sync.Mutex
	seen    []seenReq // requests that came from a client through the filter
	release chan struct{}
}

type seenReq struct{ Method, Path, Body string }

func startDaemon(t *testing.T, fake *fakeDocker) *daemon {
	d := &daemon{t: t, sock: filepath.Join(t.TempDir(), "docker.sock"), fake: fake, release: make(chan struct{})}
	ln, err := net.Listen("unix", d.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(d.serve)}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return d
}

func (d *daemon) requests() []seenReq {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]seenReq(nil), d.seen...)
}

func (d *daemon) serve(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/v1.52")
	fromEngine := strings.HasPrefix(r.UserAgent(), "Go-http-client") // the filter's own lookups
	if fromEngine {
		switch {
		case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/json"):
			ref := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json")
			c, err := d.fake.InspectContainer(context.Background(), ref)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			doc := map[string]any{"Id": c.ID, "Name": "/" + c.Name, "Config": map[string]any{"Labels": c.Labels}, "HostConfig": c.HostConfig,
				"NetworkSettings": map[string]any{"Networks": map[string]any{}}}
			json.NewEncoder(w).Encode(doc)
			return
		case strings.HasPrefix(p, "/networks/"):
			n, err := d.fake.InspectNetwork(context.Background(), strings.TrimPrefix(p, "/networks/"))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"Id": n.ID, "Name": n.Name})
			return
		case p == "/_ping":
			io.WriteString(w, "OK")
			return
		}
	}
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.seen = append(d.seen, seenReq{r.Method, r.URL.Path, string(body)})
	d.mu.Unlock()
	switch {
	case strings.HasSuffix(p, "/exec") && r.Method == "POST":
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"Id":"%s"}`, strings.Repeat("e", 64))
	case strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/start"):
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		data, _ := io.ReadAll(buf) // returns when the client side is half-closed
		io.WriteString(conn, "GOT:"+string(data))
		conn.Close()
	case strings.HasSuffix(p, "/logs"):
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "first\n")
		w.(http.Flusher).Flush()
		<-d.release
		io.WriteString(w, "second\n")
	case strings.HasSuffix(p, "/json") && (strings.Contains(p, "rabbitmq") || strings.Contains(p, hexID(0x34))):
		io.WriteString(w, `{"Id":"`+hexID('4')+`","Name":"/dockworks_rabbitmq_3","State":{"Running":true},"Config":{"Tty":false,"Env":["SECRET_ENV=hunter2"],"Labels":{"a":"b"}},"HostConfig":{"Binds":["/x:/y"]},"Mounts":[{"Source":"/x"}]}`)
	default:
		fmt.Fprint(w, "upstream-answer")
	}
}

// filterUnderTest starts a filter (its own socket) in front of the daemon and returns an http client for it.
type filterUnderTest struct {
	sock string
	logs *bytes.Buffer
	lmu  *sync.Mutex
	srv  *http.Server
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func startFilter(t *testing.T, d *daemon, mode string) *filterUnderTest {
	cfg := testConfig(t, mode)
	cfg.Upstream = d.sock
	f := &filterUnderTest{sock: filepath.Join(t.TempDir(), "filter.sock"), logs: &bytes.Buffer{}, lmu: &sync.Mutex{}}
	out := log.New(lockedWriter{f.lmu, f.logs}, "", 0)
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = &http.Server{Handler: NewServer(cfg, NewDockerSocket(d.sock), out)}
	go f.srv.Serve(ln)
	t.Cleanup(func() { f.srv.Close() })
	return f
}

func (f *filterUnderTest) log() string { f.lmu.Lock(); defer f.lmu.Unlock(); return f.logs.String() }

func (f *filterUnderTest) client() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", f.sock)
	}, DisableKeepAlives: true}}
}

func (f *filterUnderTest) do(method, path, body string) (int, string) {
	req, _ := http.NewRequest(method, "http://filter"+path, strings.NewReader(body))
	req.Header.Set("User-Agent", "test-client")
	resp, err := f.client().Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestReportModeForwardsAndLogsWouldDeny(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeReport)
	code, body := f.do("GET", "/containers/dockworks_traefik_3-8/json", "")
	if code != 200 || body != "upstream-answer" {
		t.Fatalf("report mode refuses nothing: %d %q", code, body)
	}
	if got := d.requests(); len(got) != 1 || got[0].Path != "/containers/dockworks_traefik_3-8/json" {
		t.Errorf("the request must reach Docker untouched: %+v", got)
	}
	got := lines(f.log())
	if len(got) != 1 || !strings.Contains(got[0], "decision=would_deny") || !strings.Contains(got[0], "rule=target-platform") ||
		!strings.Contains(got[0], `target="dockworks_traefik_3-8"`) || !strings.Contains(got[0], "client=test") {
		t.Errorf("one decision line expected, got %q", got)
	}
	code, _ = f.do("GET", "/containers/zaken-acc-database-1/json", "")
	got = lines(f.log())
	if code != 200 || len(got) != 2 || !strings.Contains(got[1], "decision=would_allow rule=container-read") || strings.Contains(got[1], "path=") {
		t.Errorf("an allowed request logs one would_allow line without a path: %q", got)
	}
}

func TestEnforceModeRefusesAndRewrites(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeEnforce)
	code, body := f.do("GET", "/containers/dockworks_traefik_3-8/json", "")
	if code != 403 || !strings.Contains(body, "target-platform") {
		t.Fatalf("enforce mode refuses: %d %q", code, body)
	}
	if len(d.requests()) != 0 {
		t.Errorf("a refused request must never reach Docker: %+v", d.requests())
	}
	if !strings.Contains(f.log(), "decision=deny rule=target-platform") {
		t.Errorf("log: %s", f.log())
	}
	code, _ = f.do("POST", "/v1.52/containers/zaken-acc-database-1/stop?t=5", "")
	got := d.requests()
	if code != 200 || len(got) != 1 || got[0].Path != "/v1.52/containers/"+hexID('a')+"/stop" {
		t.Errorf("a name must reach Docker as the full id, with the version prefix kept: %d %+v", code, got)
	}
}

func TestBodiesAreReencodedInEnforceModeOnly(t *testing.T) {
	raw := `{"Cmd":["id"],"Privileged":true,"privileged":false}`
	for mode, wantSame := range map[string]bool{ModeReport: true, ModeEnforce: false} {
		d := startDaemon(t, newFake())
		f := startFilter(t, d, mode)
		if code, _ := f.do("POST", "/containers/zaken-acc-database-1/exec", raw); code != 201 {
			t.Fatalf("%s: exec create answered %d", mode, code)
		}
		sent := d.requests()[0].Body
		if (sent == raw) != wantSame {
			t.Errorf("%s: forwarded body %q (original %q)", mode, sent, raw)
		}
		if mode == ModeEnforce && strings.Count(strings.ToLower(sent), "privileged") != 1 {
			t.Errorf("enforce: one value per field expected: %q", sent)
		}
	}
}

// raw talks HTTP on a fresh connection so that odd requests and upgrades are sent exactly as written.
func (f *filterUnderTest) raw(t *testing.T) (*net.UnixConn, *bufio.Reader) {
	c, err := net.Dial("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c.(*net.UnixConn), bufio.NewReader(c)
}

func execStart(t *testing.T, f *filterUnderTest, id string) (status string, output string) {
	c, r := f.raw(t)
	body := `{"Detach":false,"Tty":false}`
	fmt.Fprintf(c, "POST /exec/%s/start HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", id, len(body), body)
	status, _ = r.ReadString('\n')
	for {
		l, err := r.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	if !strings.Contains(status, "101") {
		return strings.TrimSpace(status), ""
	}
	io.WriteString(c, "stdin-data") // like `docker exec -i ... < file`
	c.CloseWrite()                  // end of input, the output must still arrive
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, _ := io.ReadAll(r)
	return strings.TrimSpace(status), string(b)
}

func TestExecFromCreateToStartWithHalfClose(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeEnforce)
	code, body := f.do("POST", "/containers/zaken-acc-database-1/exec", `{"Cmd":["pg_restore"],"AttachStdin":true}`)
	if code != 201 || !strings.Contains(body, strings.Repeat("e", 64)) {
		t.Fatalf("create: %d %s", code, body)
	}
	status, out := execStart(t, f, strings.Repeat("e", 64))
	if !strings.Contains(status, "101") || out != "GOT:stdin-data" {
		t.Errorf("a half-closed input must not cut the output: %q %q", status, out)
	}
	if !strings.Contains(f.log(), "rule=exec-start") {
		t.Errorf("log: %s", f.log())
	}

	// a filter restart forgets every exec id: the same start is refused
	f2 := startFilter(t, d, ModeEnforce)
	status, _ = execStart(t, f2, strings.Repeat("e", 64))
	if !strings.Contains(status, "403") || !strings.Contains(f2.log(), "rule=exec-unknown") {
		t.Errorf("after a restart the exec id is unknown: %q %s", status, f2.log())
	}
}

func TestReportModeStreamsUpgradesEvenWhenItWouldDeny(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeReport)
	status, out := execStart(t, f, strings.Repeat("7", 64)) // never created through the filter
	if !strings.Contains(status, "101") || out != "GOT:stdin-data" {
		t.Errorf("report mode must forward the stream: %q %q", status, out)
	}
	if !strings.Contains(f.log(), "decision=would_deny rule=exec-unknown") {
		t.Errorf("log: %s", f.log())
	}
}

func TestLogsStream(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeReport)
	req, _ := http.NewRequest("GET", "http://filter/containers/zaken-acc-database-1/logs?follow=1", nil)
	resp, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	got := make(chan string, 1)
	go func() { l, _ := r.ReadString('\n'); got <- l }()
	select {
	case l := <-got:
		if l != "first\n" {
			t.Errorf("first chunk: %q", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the first chunk must arrive while the upstream is still writing")
	}
	close(d.release)
}

func TestLogsHoldNoBodiesQueriesOrEnvironment(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeReport)
	create := createBody(func(b, hc, _ m) { b["Env"] = []string{"TOKEN=SECRETVALUE"}; hc["Privileged"] = true })
	f.do("POST", "/containers/create?name=zaken-acc-web-1&secret=SECRETQUERY", create)
	f.do("POST", "/containers/zaken-acc-database-1/exec?x=SECRETQUERY", `{"Cmd":["echo","SECRETVALUE"],"Privileged":true}`)
	f.do("POST", "/containers/create", `{"Env":["A=SECRETVALUE"],"Bogus":1}`)
	out := f.log()
	for _, secret := range []string{"SECRETVALUE", "SECRETQUERY", "TOKEN", "echo"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log must not hold %q:\n%s", secret, out)
		}
	}
	if len(lines(out)) != 3 {
		t.Errorf("one line per decision, got:\n%s", out)
	}
	if !strings.Contains(out, "rule=hc-privileged") || !strings.Contains(out, "rule=exec-privileged") || !strings.Contains(out, "rule=body-invalid") {
		t.Errorf("rule ids expected:\n%s", out)
	}
}

func TestEveryRequestOnAKeptAliveConnectionIsJudged(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeEnforce)
	c, r := f.raw(t)
	send := func(path string) string {
		fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: docker\r\n\r\n", path)
		status, _ := r.ReadString('\n')
		n := 0
		for {
			l, _ := r.ReadString('\n')
			if strings.HasPrefix(strings.ToLower(l), "content-length:") {
				fmt.Sscanf(l[len("content-length:"):], "%d", &n)
			}
			if l == "\r\n" || l == "" {
				break
			}
		}
		io.CopyN(io.Discard, r, int64(n))
		return strings.TrimSpace(status)
	}
	s1 := send("/containers/zaken-acc-database-1/json")
	s2 := send("/containers/dockworks_traefik_3-8/json")
	s3 := send("/containers/zaken-acc-database-1/json")
	if !strings.Contains(s1, "200") || !strings.Contains(s2, "403") || !strings.Contains(s3, "200") {
		t.Errorf("each request has its own verdict: %q %q %q", s1, s2, s3)
	}
}

func TestPathsThatCouldBeReadTwoWaysAreRefused(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeEnforce)
	for _, p := range []string{"/containers/../info", "/containers/zaken-acc-database-1/json/", "/v1.99/info", "/v1.20/info", "/containers/x%2Fy/json", "//info"} {
		c, r := f.raw(t)
		fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: docker\r\n\r\n", p)
		status, _ := r.ReadString('\n')
		if !strings.Contains(status, "403") && !strings.Contains(status, "400") && !strings.Contains(status, "301") {
			t.Errorf("%s must not reach Docker: %q", p, status)
		}
	}
	if n := len(d.requests()); n != 0 {
		t.Errorf("nothing may reach Docker: %+v", d.requests())
	}
}

func TestHealthEndpoint(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeReport)
	if code, _ := f.do("GET", "/_filter/health", ""); code != 200 {
		t.Errorf("health: %d", code)
	}
	if f.log() != "" {
		t.Errorf("health checks must not fill the log: %q", f.log())
	}
}

func TestHealthcheckCommand(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeReport)
	cfg := testConfig(t, ModeReport)
	cfg.Listen = f.sock
	if healthcheck(cfg) != 0 {
		t.Error("healthcheck must pass while the filter and Docker answer")
	}
	cfg.Listen = filepath.Join(os.TempDir(), "no-such-filter.sock")
	if healthcheck(cfg) == 0 {
		t.Error("healthcheck must fail without a filter")
	}
}

func TestInspectOfTheExecTargetIsReducedInEnforceModeOnly(t *testing.T) {
	d := startDaemon(t, newFake())
	report := startFilter(t, d, ModeReport)
	if code, body := report.do("GET", "/containers/dockworks_rabbitmq_3/json", ""); code != 200 || !strings.Contains(body, "hunter2") {
		t.Errorf("report mode forwards the whole answer: %d %s", code, body)
	}
	enforce := startFilter(t, d, ModeEnforce)
	code, body := enforce.do("GET", "/containers/dockworks_rabbitmq_3/json", "")
	if code != 200 || strings.Contains(body, "hunter2") || strings.Contains(body, "Mounts") || strings.Contains(body, "Labels") ||
		!strings.Contains(body, `"Id":"`+hexID('4')+`"`) || !strings.Contains(body, `"Running":true`) || !strings.Contains(body, `"Tty":false`) {
		t.Errorf("enforce mode reduces the answer to id, name and state: %d %s", code, body)
	}
}

func TestExecCreateThatIsDeniedStaysDeniedAtStart(t *testing.T) {
	d := startDaemon(t, newFake())
	f := startFilter(t, d, ModeReport) // report mode: Docker creates it anyway
	f.do("POST", "/containers/zaken-acc-database-1/exec", `{"Cmd":["id"],"Mystery":1}`)
	status, _ := execStart(t, f, strings.Repeat("e", 64))
	if !strings.Contains(status, "101") || !strings.Contains(f.log(), "rule=exec-denied") {
		t.Errorf("the start of an exec whose create was denied is logged as denied: %q\n%s", status, f.log())
	}
}
