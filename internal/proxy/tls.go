package proxy

import (
	"crypto/tls"
	"fmt"
	"sync/atomic"
)

// atomic tls cert holder for hot reloads
type CertStore struct {
	cert atomic.Pointer[tls.Certificate]
}

func NewCertStore(certFile, keyFile string) (*CertStore, error) {
	cs := &CertStore{}
	if err := cs.Reload(certFile, keyFile); err != nil {
		return nil, err
	}
	return cs, nil
}

// keeps current cert on load error
func (cs *CertStore) Reload(certFile, keyFile string) error {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("load tls key pair: %w", err)
	}
	cs.cert.Store(&pair)
	return nil
}

func (cs *CertStore) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return cs.cert.Load(), nil
}

func (cs *CertStore) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: cs.GetCertificate,
	}
}
