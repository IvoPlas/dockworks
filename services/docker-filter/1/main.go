// docker-filter is a small Docker API filter: the Zaken CI runners talk to it over a unix socket
// instead of the raw Docker socket. It decides per request, from a versioned rule table, whether a job
// may do that; in report mode it only logs what it would refuse.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	cfg, err := ConfigFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "docker-filter:", err)
		os.Exit(2)
	}
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck(cfg))
	}
	out := log.New(os.Stdout, "", log.LstdFlags|log.LUTC)

	os.Remove(cfg.Listen) // a stale socket of the previous run
	ln, err := net.Listen("unix", cfg.Listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "docker-filter:", err)
		os.Exit(1)
	}
	if err := os.Chmod(cfg.Listen, 0o660); err != nil {
		fmt.Fprintln(os.Stderr, "docker-filter:", err)
		os.Exit(1)
	}
	srv := &http.Server{
		Handler:           NewServer(cfg, NewDockerSocket(cfg.Upstream), out),
		ReadHeaderTimeout: 10 * time.Second,
	}
	out.Printf("level=info msg=start client=%s mode=%s listen=%s rules=%d", cfg.Client, cfg.Mode, cfg.Listen, len(ruleDocs))

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-stop
		out.Printf("level=info msg=stop client=%s", cfg.Client)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}()
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		out.Printf("level=error msg=serve error=%q", err.Error())
		os.Exit(1)
	}
}

// healthcheck asks the running filter (through its own socket) whether Docker answers behind it.
func healthcheck(cfg *Config) int {
	c := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", cfg.Listen)
		}},
	}
	resp, err := c.Get("http://filter/_filter/health")
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
