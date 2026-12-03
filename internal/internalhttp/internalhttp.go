// Package internalhttp connects the built-in healthcheck and SSH TUI to the
// internal listener.
package internalhttp

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"windshift/internal/utils"
)

// BaseURL returns the base URL the internal listener is reachable at: the
// dial address for the configured bind host, the given port, the normalized
// context path, and the https scheme when direct TLS is configured. The URL is
// serialized through net/url so an IPv6 zone identifier is escaped as %25.
func BaseURL(host, port, contextPath string, directTLS bool) string {
	if strings.TrimSpace(port) == "" {
		port = "8080"
	}
	scheme := "http"
	if directTLS {
		scheme = "https"
	}
	return (&url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(HostForDial(host), port),
		Path:   NormalizeContextPath(contextPath),
	}).String()
}

// HostForDial resolves the address an in-process client (the healthcheck and
// the SSH TUI) should dial for a listener bound to bindHost. A specific bind
// address is dialed directly. An empty or wildcard bind (0.0.0.0 or ::) is
// reached over loopback of the same IP family: 127.0.0.1 for IPv4/empty and
// ::1 for IPv6. Hostnames pass through unchanged.
func HostForDial(bindHost string) string {
	host := utils.NormalizeBindHost(bindHost)
	if host == "" {
		return "127.0.0.1"
	}
	ipPart := host
	if zone := strings.IndexByte(ipPart, '%'); zone >= 0 {
		ipPart = ipPart[:zone]
	}
	if ip := net.ParseIP(ipPart); ip != nil && ip.IsUnspecified() {
		if ip.To4() == nil {
			return "::1"
		}
		return "127.0.0.1"
	}
	return host
}

// NormalizeContextPath returns the context path with a leading slash and no
// trailing slash, or "" for the root.
func NormalizeContextPath(contextPath string) string {
	p := strings.TrimSpace(contextPath)
	if p == "" || p == "/" {
		return ""
	}
	return "/" + strings.Trim(p, "/")
}

// Client returns an HTTP client for the internal listener that pins certPath
// when set. The transport is cloned from the default and has its proxy
// disabled: the internal listener is always dialed directly, even when the bind
// is a non-loopback address that HTTP_PROXY would otherwise capture.
func Client(certPath string, timeout time.Duration) (*http.Client, error) {
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("internal HTTP: http.DefaultTransport is not *http.Transport")
	}
	transport := defaultTransport.Clone()
	transport.Proxy = nil

	if strings.TrimSpace(certPath) != "" {
		leaf, err := loadLeafCertificate(certPath)
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// codeql[go/disabled-certificate-check] standard verification is
			// replaced by an exact leaf pin in VerifyConnection.
			InsecureSkipVerify: true, //nolint:gosec // pinned in VerifyConnection
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("internal TLS: server presented no certificate")
				}
				if !cs.PeerCertificates[0].Equal(leaf) {
					return errors.New("internal TLS: presented certificate does not match the configured certificate")
				}
				return nil
			},
		}
	}

	return &http.Client{Timeout: timeout, Transport: transport}, nil
}

func loadLeafCertificate(certPath string) (*x509.Certificate, error) {
	pemBytes, err := os.ReadFile(certPath) //nolint:gosec // operator-configured TLS certificate path
	if err != nil {
		return nil, fmt.Errorf("read internal TLS certificate: %w", err)
	}
	for len(pemBytes) > 0 {
		var block *pem.Block
		block, pemBytes = pem.Decode(pemBytes)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		leaf, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse internal TLS certificate: %w", err)
		}
		return leaf, nil
	}
	return nil, fmt.Errorf("internal TLS certificate %q has no PEM certificate block", certPath)
}
