// Package proxy is the egress allowlist. It is advisory: a process that ignores
// HTTP_PROXY still gets out, because TSI gives the guest the host's routing.
package proxy

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

type Proxy struct {
	Allow []string
	Addr  string
	Log   *log.Logger
}

func HostAllowed(host string, allow []string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	for _, entry := range allow {
		rule := strings.ToLower(strings.TrimSpace(entry))
		if rule == "" {
			continue
		}
		switch {
		case strings.HasPrefix(rule, "*."):
			suffix := rule[1:]
			if strings.HasSuffix(host, suffix) || host == rule[2:] {
				return true
			}
		case strings.HasPrefix(rule, "."):
			if strings.HasSuffix(host, rule) || host == rule[1:] {
				return true
			}
		case rule == host:
			return true
		}
	}
	return false
}

func (p *Proxy) ListenAndServe() error {
	ln, err := net.Listen("tcp", p.Addr)
	if err != nil {
		return fmt.Errorf("cannot bind proxy on %s: %w", p.Addr, err)
	}
	p.logf("listening on %s allow=[%s]", p.Addr, strings.Join(p.Allow, " "))
	return p.Serve(ln)
}

// Serve accepts connections on an already-bound listener.
func (p *Proxy) Serve(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go p.handle(conn)
	}
}

func (p *Proxy) logf(format string, args ...any) {
	if p.Log != nil {
		p.Log.Printf(format, args...)
	}
}

func (p *Proxy) handle(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	if req.Method == http.MethodConnect {
		p.tunnel(conn, req)
		return
	}
	p.forward(conn, req)
}

func (p *Proxy) deny(conn net.Conn, code int, reason, host string) {
	p.logf("DENY %s %s", host, reason)
	body := fmt.Sprintf("psbx: blocked by sandbox network policy (%s)\n", reason)
	fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: text/plain\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s",
		code, reason, len(body), body)
}

func (p *Proxy) tunnel(conn net.Conn, req *http.Request) {
	host := req.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		host += ":443"
	}
	if !HostAllowed(host, p.Allow) {
		p.deny(conn, http.StatusForbidden, "not allowlisted", host)
		return
	}
	upstream, err := net.DialTimeout("tcp", host, 15*time.Second)
	if err != nil {
		p.logf("FAIL %s %v", host, err)
		fmt.Fprint(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer upstream.Close()
	p.logf("CONNECT %s", host)
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
	<-done
}

var transport = &http.Transport{
	Proxy:               nil,
	MaxIdleConns:        64,
	IdleConnTimeout:     90 * time.Second,
	TLSHandshakeTimeout: 15 * time.Second,
}

func (p *Proxy) forward(conn net.Conn, req *http.Request) {
	if req.URL == nil || req.URL.Host == "" {
		p.deny(conn, http.StatusBadRequest, "absolute URL required", "")
		return
	}
	if !HostAllowed(req.URL.Host, p.Allow) {
		p.deny(conn, http.StatusForbidden, "not allowlisted", req.URL.Host)
		return
	}
	out := req.Clone(req.Context())
	out.RequestURI = ""
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Proxy-Authorization")
	p.logf("%s %s", req.Method, req.URL.String())
	resp, err := transport.RoundTrip(out)
	if err != nil {
		p.logf("FAIL %s %v", req.URL.Host, err)
		fmt.Fprint(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer resp.Body.Close()
	_ = resp.Write(conn)
}
