package proxy

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"psbx/internal/paths"
)

const egressScript = `#!/bin/sh
set -eu
ADDR="${1:-169.254.169.254:8899}"
IP="${ADDR%%:*}"
nft delete table inet psbx 2>/dev/null || true
nft add table inet psbx
nft 'add chain inet psbx out { type nat hook output priority dstnat; policy accept; }'
nft add rule inet psbx out ip daddr "$IP" accept
nft add rule inet psbx out tcp dport 80 dnat ip to "$ADDR"
nft add rule inet psbx out tcp dport 443 dnat ip to "$ADDR"
`

// EnsureEgressHook writes an OCI prestart hook that redirects guest egress to
// the proxy from inside the container's network namespace. Prestart hooks run
// before pivot_root, so the host's nft binary is reachable.
func EnsureEgressHook(addr string) (string, error) {
	dir := filepath.Join(paths.DataDir(), "hooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	script := filepath.Join(dir, "psbx-egress.sh")
	if err := os.WriteFile(script, []byte(egressScript), 0o755); err != nil {
		return "", err
	}
	hook := map[string]any{
		"version": "1.0.0",
		"hook": map[string]any{
			"path": script,
			"args": []string{"psbx-egress", addr},
			"env":  []string{"PATH=/usr/bin:/usr/sbin:/bin:/sbin"},
		},
		"when":   map[string]any{"always": true},
		"stages": []string{"createContainer"},
	}
	payload, err := json.MarshalIndent(hook, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "psbx-egress.json"), payload, 0o644); err != nil {
		return "", err
	}
	return dir, nil
}

// handleTransparent serves a connection that was DNATed here, so the client
// never spoke proxy protocol: HTTPS arrives as raw TLS and HTTP as a plain
// request with a Host header.
func (p *Proxy) handleTransparent(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	if first[0] == 0x16 {
		p.transparentTLS(conn, br)
		return
	}
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	host := req.Host
	if host == "" {
		return
	}
	if !HostAllowed(host, p.Allow) {
		p.deny(conn, http.StatusForbidden, "not allowlisted", host)
		return
	}
	req.URL.Scheme = "http"
	req.URL.Host = host
	req.RequestURI = ""
	p.inject(req, hostOnly(host))
	resp, err := transport.RoundTrip(req)
	if err != nil {
		fmt.Fprint(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer resp.Body.Close()
	_ = resp.Write(conn)
}

// peekedConn keeps the bytes already buffered by the sniffer readable.
type peekedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (p *Proxy) transparentTLS(conn net.Conn, br *bufio.Reader) {
	if p.CA == nil {
		return
	}
	var sni string
	tlsConn := tls.Server(&peekedConn{Conn: conn, r: br}, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			sni = hello.ServerName
			if sni == "" {
				return nil, fmt.Errorf("no SNI in ClientHello")
			}
			return p.CA.Leaf(sni)
		},
	})
	if err := tlsConn.Handshake(); err != nil {
		p.logf("transparent handshake: %v", err)
		return
	}
	defer tlsConn.Close()
	if !HostAllowed(sni, p.Allow) {
		p.logf("DENY %s (transparent, not allowlisted)", sni)
		return
	}
	p.logf("TRANSPARENT %s", sni)
	reader := bufio.NewReader(tlsConn)
	for {
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		req.URL.Scheme = "https"
		req.URL.Host = sni + ":443"
		req.RequestURI = ""
		req.Header.Del("Proxy-Connection")
		p.inject(req, sni)
		resp, err := transport.RoundTrip(req)
		if err != nil {
			p.logf("transparent upstream %s: %v", sni, err)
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

// ServeTransparent accepts DNATed connections for the redirect mode.
func (p *Proxy) ServeTransparent(ln net.Listener) error {
	p.logf("transparent listener on %s", p.Addr)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go p.handleTransparent(conn)
	}
}

// ListenTransparent binds and serves the redirect mode.
func (p *Proxy) ListenTransparent() error {
	ln, err := net.Listen("tcp", p.Addr)
	if err != nil {
		return fmt.Errorf("cannot bind transparent proxy on %s: %w", p.Addr, err)
	}
	return p.ServeTransparent(ln)
}
