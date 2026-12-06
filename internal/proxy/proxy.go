// Package proxy is the egress allowlist plus credential injection.
//
// Hosts with an injection rule are intercepted: the sandbox only ever sees a
// sentinel value, and the real secret is substituted on the host after the
// request has left the VM. Every other host is tunneled untouched.
package proxy

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

// InjectRule replaces Sentinel with Value in outbound headers for one host.
type InjectRule struct {
	Host     string
	Header   string
	Secret   string
	Prefix   string
	Sentinel string
	Value    string
}

// Sentinel is the placeholder a sandbox is given instead of a real secret.
func Sentinel(secret string) string { return "psbx-sentinel-" + secret }

type Proxy struct {
	Allow  []string
	Addr   string
	Log    *log.Logger
	CA     *CA
	Rules  []InjectRule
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

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

func (p *Proxy) ruleFor(host string) (InjectRule, bool) {
	for _, rule := range p.Rules {
		if strings.EqualFold(rule.Host, host) {
			return rule, true
		}
	}
	return InjectRule{}, false
}

func (p *Proxy) ListenAndServe() error {
	ln, err := net.Listen("tcp", p.Addr)
	if err != nil {
		return fmt.Errorf("cannot bind proxy on %s: %w", p.Addr, err)
	}
	p.logf("listening on %s allow=[%s] inject=%d host(s)", p.Addr, strings.Join(p.Allow, " "), len(p.Rules))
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
		p.connect(conn, req)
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

func (p *Proxy) connect(conn net.Conn, req *http.Request) {
	hostport := req.Host
	if _, _, err := net.SplitHostPort(hostport); err != nil {
		hostport += ":443"
	}
	if !HostAllowed(hostport, p.Allow) {
		p.deny(conn, http.StatusForbidden, "not allowlisted", hostport)
		return
	}
	if _, ok := p.ruleFor(hostOnly(hostport)); ok && p.CA != nil {
		p.mitm(conn, hostport)
		return
	}
	p.tunnel(conn, hostport)
}

func (p *Proxy) tunnel(conn net.Conn, hostport string) {
	upstream, err := net.DialTimeout("tcp", hostport, 15*time.Second)
	if err != nil {
		p.logf("FAIL %s %v", hostport, err)
		fmt.Fprint(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer upstream.Close()
	p.logf("CONNECT %s", hostport)
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
	<-done
}

// mitm terminates TLS with a per-host certificate so headers can be rewritten.
func (p *Proxy) mitm(conn net.Conn, hostport string) {
	host := hostOnly(hostport)
	leaf, err := p.CA.Leaf(host)
	if err != nil {
		p.logf("MITM cert for %s failed: %v", host, err)
		p.deny(conn, http.StatusBadGateway, "certificate error", hostport)
		return
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	tlsConn := tls.Server(conn, &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		NextProtos:   []string{"http/1.1"},
		MinVersion:   tls.VersionTLS12,
	})
	if err := tlsConn.Handshake(); err != nil {
		p.logf("MITM handshake %s: %v", host, err)
		return
	}
	defer tlsConn.Close()
	reader := bufio.NewReader(tlsConn)
	for {
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		req.URL.Scheme = "https"
		req.URL.Host = hostport
		req.RequestURI = ""
		req.Header.Del("Proxy-Connection")
		req.Header.Del("Proxy-Authorization")
		p.inject(req, host)
		resp, err := transport.RoundTrip(req)
		if err != nil {
			p.logf("MITM upstream %s: %v", host, err)
			fmt.Fprint(tlsConn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		err = resp.Write(tlsConn)
		resp.Body.Close()
		if err != nil || req.Close || resp.Close {
			return
		}
	}
}

// inject swaps every sentinel in the request headers for the real secret.
func (p *Proxy) inject(req *http.Request, host string) {
	for _, rule := range p.Rules {
		if !strings.EqualFold(rule.Host, host) {
			continue
		}
		replaced := false
		for name, values := range req.Header {
			for i, value := range values {
				if strings.Contains(value, rule.Sentinel) {
					req.Header[name][i] = strings.ReplaceAll(value, rule.Sentinel, rule.Prefix+rule.Value)
					replaced = true
				}
			}
		}
		if rule.Header != "" && !replaced {
			req.Header.Set(rule.Header, rule.Prefix+rule.Value)
		}
		p.logf("INJECT %s %s %s (sentinel swapped on host)", req.Method, host, rule.Secret)
	}
}

var transport = &http.Transport{
	Proxy:               nil,
	MaxIdleConns:        64,
	IdleConnTimeout:     90 * time.Second,
	TLSHandshakeTimeout: 15 * time.Second,
	ForceAttemptHTTP2:   false,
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
