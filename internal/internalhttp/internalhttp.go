// Package internalhttp connects the built-in healthcheck and SSH TUI to the
// internal listener.
package internalhttp

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// BaseURL returns the loopback base URL for the internal listener: the given
// port, the normalized context path, and the https scheme when direct TLS is
// configured.
func BaseURL(port, contextPath string, directTLS bool) string {
	if strings.TrimSpace(port) == "" {
		port = "8080"
	}
	scheme := "http"
	if directTLS {
		scheme = "https"
	}
	return scheme + "://127.0.0.1:" + port + NormalizeContextPath(contextPath)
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

// Client returns a loopback HTTP client that pins certPath when set.
func Client(certPath string, timeout time.Duration) (*http.Client, error) {
	if strings.TrimSpace(certPath) == "" {
		return &http.Client{Timeout: timeout}, nil
	}
	leaf, err := loadLeafCertificate(certPath)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS12,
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
			},
		},
	}, nil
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
