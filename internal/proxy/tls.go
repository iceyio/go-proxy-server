package proxy

import (
	"crypto/tls"
	"fmt"
	"sync/atomic"
)

// CertStore holds a TLS certificate behind an atomic pointer for hot reloads.
type CertStore struct {
	cert atomic.Pointer[tls.Certificate]
}

// NewCertStore loads a certificate and private key pair from disk.
func NewCertStore(certFile, keyFile string) (*CertStore, error) {
	cs := &CertStore{}
	if err := cs.Reload(certFile, keyFile); err != nil {
		return nil, err
	}
	return cs, nil
}

// Reload loads a new keypair and swaps it in atomically.
// On error the existing certificate remains active.
func (cs *CertStore) Reload(certFile, keyFile string) error {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("load tls key pair: %w", err)
	}
	cs.cert.Store(&pair)
	return nil
}

// GetCertificate returns the currently active certificate for TLS handshakes.
func (cs *CertStore) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return cs.cert.Load(), nil
}

// TLSConfig returns a TLS 1.2+ config backed by this CertStore.
func (cs *CertStore) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: cs.GetCertificate,
	}
}
