package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

var (
	wildcardRefreshInterval = 24 * time.Hour
	wildcardRenewBefore     = 7 * 24 * time.Hour
	prefix                  = "_wildcard-"
)

type Manager struct {
	*autocert.Manager
	MatchWildcard        func(string) (string, bool)
	WildcardCertificates map[string]*tls.Certificate
	mu                   sync.RWMutex
}

func (m *Manager) Run(ctx context.Context, dns DNSClient, domains []string) {
	if len(domains) == 0 {
		return
	}
	t := time.NewTicker(wildcardRefreshInterval)
	defer t.Stop()
	for {
		err := m.LoadWildcardCerts(ctx, dns, domains)
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Panicf("ERROR: wildcard cert refresh failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Manager) TLSConfig() *tls.Config {
	c := m.Manager.TLSConfig()
	c.GetCertificate = m.GetCertificate
	return c
}

func (m *Manager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	domain, ok := m.MatchWildcard(hello.ServerName)
	if !ok {
		return m.Manager.GetCertificate(hello)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	cert := m.WildcardCertificates[domain]
	if cert != nil {
		return cert, nil
	}
	return nil, fmt.Errorf("wildcard cert for %q not found", hello.ServerName)
}

func (m *Manager) LoadWildcardCerts(ctx context.Context, dns DNSClient, domains []string) error {
	if len(domains) == 0 {
		return nil
	}
	key, err := m.loadAccountKey(ctx)
	if err != nil {
		return err
	}
	client, registered := &acme.Client{Key: key}, false
	certs := map[string]*tls.Certificate{}
	for _, domain := range domains {
		cert, err := m.loadCachedCert(ctx, domain)
		if err != nil {
			return err
		} else if cert != nil {
			leaf, err := x509.ParseCertificate(cert.Certificate[0])
			if err != nil || time.Now().After(leaf.NotAfter.Add(-wildcardRenewBefore)) {
				cert = nil
			}
		}
		if cert == nil {
			if !registered {
				_, err := client.Register(ctx,
					&acme.Account{Contact: []string{"mailto:" + m.Email}},
					acme.AcceptTOS,
				)
				if err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
					return err
				}
				registered = true
			}
			cert, err = m.obtainCertificate(ctx, client, dns, domain)
			if err != nil {
				return fmt.Errorf("wildcard %q: %w", domain, err)
			} else if err := m.saveCachedCertificate(ctx, domain, cert); err != nil {
				return err
			}
		}
		certs[domain] = cert
	}
	m.mu.Lock()
	m.WildcardCertificates = certs
	m.mu.Unlock()
	return nil
}

func (m *Manager) loadAccountKey(ctx context.Context) (*ecdsa.PrivateKey, error) {
	keyName := "acme_account+key" // piggyback on x/autocert accountKey
	bs, err := m.Cache.Get(ctx, keyName)
	if errors.Is(err, autocert.ErrCacheMiss) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, err
		}
		pemKey := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
		return key, m.Cache.Put(ctx, keyName, pemKey)
	} else if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(bs)
	return x509.ParseECPrivateKey(block.Bytes)
}

func (m *Manager) loadCachedCert(ctx context.Context, domain string) (*tls.Certificate, error) {
	if data, err := m.Cache.Get(ctx, prefix+domain); errors.Is(err, autocert.ErrCacheMiss) {
		return nil, nil
	} else if err != nil {
		return nil, err
	} else if cert, err := tls.X509KeyPair(data, data); err != nil {
		return nil, err
	} else {
		return &cert, nil
	}
}

func (m *Manager) saveCachedCertificate(ctx context.Context, domain string, cert *tls.Certificate) error {
	key := cert.PrivateKey.(*ecdsa.PrivateKey)
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	for _, b := range cert.Certificate {
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b})...)
	}
	return m.Cache.Put(ctx, prefix+domain, data)
}

func (m *Manager) obtainCertificate(ctx context.Context, c *acme.Client,
	dns DNSClient, domain string) (*tls.Certificate, error) {
	names := []string{"*." + domain, domain}
	order, err := c.AuthorizeOrder(ctx, acme.DomainIDs(names...))
	if err != nil {
		return nil, err
	}
	for _, url := range order.AuthzURLs {
		if err := m.fulfillDNSChallenge(ctx, c, dns, url); err != nil {
			return nil, err
		}
	}
	if _, err := c.WaitOrder(ctx, order.URI); err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: names[0]},
		DNSNames: names,
	}, key)
	if err != nil {
		return nil, err
	}
	der, _, err := c.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: der, PrivateKey: key}, nil
}

func (m *Manager) fulfillDNSChallenge(ctx context.Context, c *acme.Client,
	dns DNSClient, authzURL string) error {
	authz, err := c.GetAuthorization(ctx, authzURL)
	if err != nil {
		return err
	} else if authz.Status == acme.StatusValid {
		return nil
	}
	challenge := (*acme.Challenge)(nil)
	for _, ch := range authz.Challenges {
		if ch.Type == "dns-01" {
			challenge = ch
			break
		}
	}
	if challenge == nil {
		return fmt.Errorf("authorization %q has no dns-01 challenge", authz.Identifier.Value)
	}
	record, err := c.DNS01ChallengeRecord(challenge.Token)
	if err != nil {
		return err
	}
	domain := strings.TrimPrefix(authz.Identifier.Value, "*.")
	if err := dns.Create(domain, record); err != nil {
		return err
	}
	defer dns.Delete(domain, record)
	if _, err := c.Accept(ctx, challenge); err != nil {
		return err
	}
	_, err = c.WaitAuthorization(ctx, authzURL)
	return err
}
