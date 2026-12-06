package proxy

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"psbx/internal/paths"
)

const egressScript = `#!/bin/sh
set -eu
ADDR="${1:-169.254.169.254:8899}"
DNS="${2:-169.254.169.254:8898}"
PORTS="${3:-}"
ALLOW="${4:-}"
IP="${ADDR%%:*}"
nft delete table inet psbx 2>/dev/null || true
nft add table inet psbx
nft 'add chain inet psbx out { type nat hook output priority dstnat; policy accept; }'
nft add rule inet psbx out ip daddr "$IP" accept
nft add rule inet psbx out ct state new udp dport 53 dnat ip to "$DNS"
nft add rule inet psbx out ct state new tcp dport 53 dnat ip to "$DNS"
for p in $(echo "$ALLOW" | tr ',' ' '); do
  [ -n "$p" ] && nft add rule inet psbx out tcp dport "$p" accept
done
nft add rule inet psbx out ct state new tcp dport 80 dnat ip to "$ADDR"
nft add rule inet psbx out ct state new tcp dport 443 dnat ip to "$ADDR"
`

// EnsureEgressHook writes an OCI prestart hook that redirects guest egress to
// the proxy from inside the container's network namespace. Prestart hooks run
// before pivot_root, so the host's nft binary is reachable.
func EnsureEgressHook(addr, dnsAddr string, replyPorts, allowPorts []int) (string, error) {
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
			"args": []string{"psbx-egress", addr, dnsAddr, joinInts(replyPorts), joinInts(allowPorts)},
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

// qname extracts the queried name from a DNS message.
func qname(msg []byte) string {
	if len(msg) < 13 {
		return ""
	}
	var labels []string
	i := 12
	for i < len(msg) {
		l := int(msg[i])
		if l == 0 {
			break
		}
		if l > 63 || i+1+l > len(msg) {
			return ""
		}
		labels = append(labels, string(msg[i+1:i+1+l]))
		i += 1 + l
	}
	return strings.Join(labels, ".")
}

// nxdomain rewrites a query into a response with RCODE 3.
func nxdomain(msg []byte) []byte {
	if len(msg) < 12 {
		return nil
	}
	out := make([]byte, 12)
	copy(out, msg[:12])
	out[2] |= 0x80 // QR
	out[3] = (out[3] & 0xF0) | 3
	out[6], out[7], out[8], out[9] = 0, 0, 0, 0
	out[10], out[11] = 0, 0
	return out
}

// upstreamResolver reads the first nameserver from /etc/resolv.conf.
func upstreamResolver() string {
	data, err := os.ReadFile("/etc/resolv.conf")
	if err != nil {
		return "9.9.9.9:53"
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "nameserver" {
			return net.JoinHostPort(fields[1], "53")
		}
	}
	return "9.9.9.9:53"
}

// ServeDNS answers only allowlisted names, so the proxy cannot be bypassed by
// resolving a blocked host and connecting to its IP.
func (p *Proxy) ServeDNS(addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return fmt.Errorf("cannot bind dns proxy on %s: %w", addr, err)
	}
	upstream := upstreamResolver()
	p.logf("dns filter on %s -> %s", addr, upstream)
	buf := make([]byte, 1500)
	for {
		n, client, err := pc.ReadFrom(buf)
		if err != nil {
			return err
		}
		query := make([]byte, n)
		copy(query, buf[:n])
		name := qname(query)
		if name != "" && !HostAllowed(name, p.Allow) {
			p.logf("DENY dns %s", name)
			if resp := nxdomain(query); resp != nil {
				_, _ = pc.WriteTo(resp, client)
			}
			continue
		}
		p.logf("dns %s", name)
		go func(q []byte, c net.Addr) {
			conn, err := net.DialTimeout("udp", upstream, 5*time.Second)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Write(q); err != nil {
				return
			}
			reply := make([]byte, 1500)
			n, err := conn.Read(reply)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(reply[:n], c)
		}(query, client)
	}
}

func joinInts(values []int) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		parts = append(parts, strconv.Itoa(v))
	}
	return strings.Join(parts, ",")
}

// SetUpstream chains the proxy's own outbound requests through another proxy.
func SetUpstream(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	transport.Proxy = http.ProxyURL(u)
	return nil
}

// ServeDNSTCP handles the TCP path, which TSI forces via dns-option use-vc.
func (p *Proxy) ServeDNSTCP(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("cannot bind dns tcp proxy on %s: %w", addr, err)
	}
	upstream := upstreamResolver()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go func(c net.Conn) {
			defer c.Close()
			for {
				var length [2]byte
				if _, err := io.ReadFull(c, length[:]); err != nil {
					return
				}
				size := int(length[0])<<8 | int(length[1])
				if size <= 0 || size > 4096 {
					return
				}
				query := make([]byte, size)
				if _, err := io.ReadFull(c, query); err != nil {
					return
				}
				name := qname(query)
				if name != "" && !HostAllowed(name, p.Allow) {
					p.logf("DENY dns(tcp) %s", name)
					resp := nxdomain(query)
					if resp == nil {
						return
					}
					_, _ = c.Write(append([]byte{0, byte(len(resp))}, resp...))
					continue
				}
				p.logf("dns(tcp) %s", name)
				up, err := net.DialTimeout("udp", upstream, 5*time.Second)
				if err != nil {
					return
				}
				_ = up.SetDeadline(time.Now().Add(5 * time.Second))
				_, _ = up.Write(query)
				reply := make([]byte, 4096)
				n, err := up.Read(reply)
				up.Close()
				if err != nil {
					return
				}
				out := append([]byte{byte(n >> 8), byte(n)}, reply[:n]...)
				if _, err := c.Write(out); err != nil {
					return
				}
			}
		}(conn)
	}
}
