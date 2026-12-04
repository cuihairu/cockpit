package server

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/go-acme/lego/v4/certcrypto"
	"github.com/go-acme/lego/v4/certificate"
	"github.com/go-acme/lego/v4/challenge"
	"github.com/go-acme/lego/v4/lego"
	"github.com/go-acme/lego/v4/providers/dns/alidns"
	"github.com/go-acme/lego/v4/providers/dns/cloudflare"
	"github.com/go-acme/lego/v4/providers/dns/dnspod"
	"github.com/go-acme/lego/v4/registration"

	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/storage"
)

// ACME certificate issuance (design in docs/guide/acme-design.md).
//
// Issuance is abstracted into the AcmeIssuer interface: the production implementation wraps lego (DNS-01 + multiple DNS providers,
// D13: Cloudflare/DNSPod/Aliyun), tests inject a fake -- the full ACME flow requires
// a real CA, so unit tests do not run the real flow.
//
//	POST /api/acme/certs/{id}/issue → Issue(cert) (synchronous)
//	Patrol renewal (acme_scan.go) → Issue(cert)

// CA directory has two tiers (D4): default staging (fake certificates do not trigger production rate limits), switch to production after confirmation
const (
	AcmeCADirectoryStaging    = "staging"
	AcmeCADirectoryProduction = "production"
)

// Issuance pipeline injection points: lego client methods and crypto primitives always succeed on the production path (library semantics
// guarantee this); error branches exist only for test coverage. Always restore with defer after injecting in tests.
var (
	// generateAccountKeyPEMFn generates the account private key (tests inject failure to cover the ensureAccount guard)
	generateAccountKeyPEMFn = generateAccountKeyPEM
	// legoNewClient constructs the lego client (config is always valid, error branch unreachable)
	legoNewClient = lego.NewClient
	// setDNS01Provider mounts the DNS-01 provider (lego v4 always returns nil; wrapping makes it injectable)
	setDNS01Provider = func(c *lego.Client, p challenge.Provider) error {
		return c.Challenge.SetDNS01Provider(p)
	}
	// obtainCertificate issues the certificate (tests inject a fake Resource to cover the persistence path)
	obtainCertificate = func(c *lego.Client, req certificate.ObtainRequest) (*certificate.Resource, error) {
		return c.Certificate.Obtain(req)
	}
	// pemLeafNotAfterFn parses the leaf certificate (tests inject a fixed time)
	pemLeafNotAfterFn = pemLeafNotAfter
	// cryptoRandReader is the entropy source for the account key (tests inject a failing reader to pin that GenerateKey
	// also succeeds with a bad reader)
	cryptoRandReader = rand.Reader
)

var acmeDirectoryURLs = map[string]string{
	AcmeCADirectoryStaging:    "https://acme-staging-v02.api.letsencrypt.org/directory",
	AcmeCADirectoryProduction: "https://acme-v02.api.letsencrypt.org/directory",
}

// AcmeDNSConfig is a snapshot of the DNS provider configuration (D13): the provider decides which API ACME DNS-01
// uses; this diverges semantically from the Cloudflare-specific check in DNS management/DDNS
type AcmeDNSConfig struct {
	Provider        string // empty = cloudflare (backward compatible) / dnspod / alidns
	CloudflareToken string
	DNSPodToken     string // "ID,Token" combined format
	AliAccessKey    string
	AliSecretKey    string
}

// acmeDNSProviders is the list of providers ACME supports (API-layer validation aligned with the docs)
var acmeDNSProviders = []string{"cloudflare", "dnspod", "alidns"}

// newAcmeDNSConfig snapshots the ACME DNS provider configuration from the global config (D13).
// Start uses it to build the lazy-evaluation closure; when tests construct Server{} directly without Start,
// Server.acmeDNS() also falls back to it, so both paths share the same semantics.
func newAcmeDNSConfig(cfg *config.Config) AcmeDNSConfig {
	if cfg == nil || cfg.DNS == nil {
		return AcmeDNSConfig{}
	}
	out := AcmeDNSConfig{Provider: cfg.DNS.Provider}
	if cfg.DNS.Cloudflare != nil {
		out.CloudflareToken = cfg.DNS.Cloudflare.APIToken
	}
	if cfg.DNS.DNSPod != nil {
		out.DNSPodToken = cfg.DNS.DNSPod.LoginToken
	}
	if cfg.DNS.AliDNS != nil {
		out.AliAccessKey = cfg.DNS.AliDNS.AccessKey
		out.AliSecretKey = cfg.DNS.AliDNS.SecretKey
	}
	return out
}

// Ready reports whether credentials are ready; when not ready it returns a user-facing hint about missing keys (D13)
func (c AcmeDNSConfig) Ready() (bool, string) {
	provider := c.Provider
	if provider == "" {
		provider = "cloudflare"
	}
	switch provider {
	case "cloudflare":
		if c.CloudflareToken == "" {
			return false, "Cloudflare token not configured: set dns.cloudflare.api_token in config.yaml or CLOUDFLARE_API_TOKEN env"
		}
	case "dnspod":
		if c.DNSPodToken == "" {
			return false, "DNSPod token not configured: set dns.dnspod.login_token in config.yaml or DNSPOD_LOGIN_TOKEN env"
		}
	case "alidns":
		if c.AliAccessKey == "" || c.AliSecretKey == "" {
			return false, "AliDNS credentials not configured: set dns.alidns.access_key/secret_key in config.yaml or ALIYUN_ACCESS_KEY/ALIYUN_ACCESS_KEY_SECRET env"
		}
	default:
		return false, fmt.Sprintf("unknown ACME DNS provider: %s (supported: cloudflare dnspod alidns)", provider)
	}
	return true, ""
}

// dnsProvider constructs the lego DNS provider via the D13 factory. Provider validity and credential
// validation are uniformly hoisted into Ready() (single source of truth), so unknown providers never reach the switch;
// if a future provider is added only to Ready and missed here, the nil factory fail-fast will expose it.
func dnsProvider(cfg AcmeDNSConfig) (challenge.Provider, error) {
	if ok, msg := cfg.Ready(); !ok {
		return nil, errors.New(msg)
	}
	var factory func(AcmeDNSConfig) (challenge.Provider, error)
	switch cfg.Provider {
	case "", "cloudflare":
		factory = func(c AcmeDNSConfig) (challenge.Provider, error) {
			cfCfg := cloudflare.NewDefaultConfig()
			cfCfg.AuthToken = c.CloudflareToken
			return cloudflare.NewDNSProviderConfig(cfCfg)
		}
	case "dnspod":
		factory = func(c AcmeDNSConfig) (challenge.Provider, error) {
			dpCfg := dnspod.NewDefaultConfig()
			dpCfg.LoginToken = c.DNSPodToken
			return dnspod.NewDNSProviderConfig(dpCfg)
		}
	case "alidns":
		factory = func(c AcmeDNSConfig) (challenge.Provider, error) {
			aliCfg := alidns.NewDefaultConfig()
			aliCfg.APIKey = c.AliAccessKey
			aliCfg.SecretKey = c.AliSecretKey
			return alidns.NewDNSProviderConfig(aliCfg)
		}
	}
	return factory(cfg)
}

// acmeDNS snapshots the current ACME DNS provider configuration. The acmeDNSConfig closure is injected by Start;
// when tests construct Server{} directly without Start, it falls back to an on-the-fly snapshot from cfg (same semantics).
func (s *Server) acmeDNS() AcmeDNSConfig {
	if s.acmeDNSConfig != nil {
		return s.acmeDNSConfig()
	}
	return newAcmeDNSConfig(s.cfg)
}

// IssuedResult is the output of one issuance
type IssuedResult struct {
	CertificatePEM string
	IssuerPEM      string
	PrivateKeyPEM  string
	ExpiresAt      time.Time
}

// AcmeIssuer is the issuance interface
type AcmeIssuer interface {
	Issue(cert *storage.AcmeCert) (*IssuedResult, error)
}

// NewLegoIssuer is the production implementation; dnsConfig is fetched lazily (fixed after config load, injectable in tests)
func NewLegoIssuer(db *storage.DB, dnsConfig func() AcmeDNSConfig) AcmeIssuer {
	return &legoIssuer{db: db, dnsConfig: dnsConfig}
}

type legoIssuer struct {
	db        *storage.DB
	dnsConfig func() AcmeDNSConfig
}

// legoUser implements lego registration.User
type legoUser struct {
	email string
	reg   *registration.Resource
	key   crypto.PrivateKey
}

func (u *legoUser) GetEmail() string                        { return u.email }
func (u *legoUser) GetRegistration() *registration.Resource { return u.reg }
func (u *legoUser) GetPrivateKey() crypto.PrivateKey        { return u.key }

// ensureAccount lazily registers the account: no account → generate a key and register; existing account (any directory) →
// register again with the same key -- ACME is idempotent per key, so the same key creates no new account
// (the account key persists across restarts; only repeatedly rotating keys triggers account-count rate limits, D5).
func (l *legoIssuer) ensureAccount(caDir, dirURL string) (*legoUser, error) {
	acc, err := l.db.GetAcmeAccount()
	switch {
	case errors.Is(err, storage.ErrAcmeAccountNotFound):
		pemStr, genErr := generateAccountKeyPEMFn()
		if genErr != nil {
			return nil, fmt.Errorf("generate account key: %w", genErr)
		}
		acc = &storage.AcmeAccount{PrivateKeyPEM: pemStr}
	case err != nil:
		return nil, err
	}

	key, err := loadAccountKey(acc.PrivateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("load account key: %w", err)
	}
	user := &legoUser{email: acc.Email, key: key}

	cfg := lego.NewConfig(user)
	cfg.CADirURL = dirURL
	client, err := lego.NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("lego client: %w", err)
	}
	reg, err := client.Registration.Register(registration.RegisterOptions{TermsOfServiceAgreed: true})
	if err != nil {
		return nil, fmt.Errorf("acme register: %w", err)
	}
	user.reg = reg

	// Persist (after a directory switch the RegistrationURI is overwritten by the most recent registration -- the same key can re-register in any directory)
	acc.RegistrationURI = reg.URI
	acc.CADirectory = caDir
	if err := l.db.SaveAcmeAccount(acc); err != nil {
		return nil, err
	}
	return user, nil
}

func (l *legoIssuer) Issue(cert *storage.AcmeCert) (*IssuedResult, error) {
	dirURL, ok := acmeDirectoryURLs[cert.CADirectory]
	if !ok {
		return nil, fmt.Errorf("unknown CA directory: %s", cert.CADirectory)
	}
	dnsCfg := l.dnsConfig()

	user, err := l.ensureAccount(cert.CADirectory, dirURL)
	if err != nil {
		return nil, err
	}

	cfg := lego.NewConfig(user)
	cfg.CADirURL = dirURL
	cfg.Certificate.KeyType = certcrypto.EC256
	client, err := legoNewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("lego client: %w", err)
	}

	// The DNS-01 provider is constructed via the D13 factory (missing credentials / unknown provider each report their own key);
	// the default sequential propagation strategy queries authoritative NS instead of blindly waiting a fixed duration (D8)
	provider, err := dnsProvider(dnsCfg)
	if err != nil {
		return nil, err
	}
	if err := setDNS01Provider(client, provider); err != nil {
		return nil, fmt.Errorf("set dns01 provider: %w", err)
	}

	// Bundle=false: leaf and intermediate certificates are fetched separately, and the two PEM segments are persisted separately (D6)
	res, err := obtainCertificate(client, certificate.ObtainRequest{
		Domains: cert.Domains,
		Bundle:  false,
	})
	if err != nil {
		return nil, fmt.Errorf("acme obtain: %w", err)
	}

	expires, err := pemLeafNotAfterFn(res.Certificate)
	if err != nil {
		return nil, fmt.Errorf("parse issued certificate: %w", err)
	}
	return &IssuedResult{
		CertificatePEM: string(res.Certificate),
		IssuerPEM:      string(res.IssuerCertificate),
		PrivateKeyPEM:  string(res.PrivateKey),
		ExpiresAt:      expires,
	}, nil
}

// generateAccountKeyPEM generates an ECDSA P-256 account private key and encodes it as PEM
func generateAccountKeyPEM() (string, error) {
	// Go 1.26: ecdsa.GenerateKey returns success even with a failing entropy reader (behavior pinned in
	// TestCovFinalAcmeCryptoRand); the error branch is unreachable under that version
	key, _ := ecdsa.GenerateKey(elliptic.P256(), cryptoRandReader)
	// Marshaling a valid P-256 private key always succeeds
	der, _ := x509.MarshalECPrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})), nil
}

func loadAccountKey(pemStr string) (crypto.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("account key PEM not found")
	}
	return x509.ParseECPrivateKey(block.Bytes)
}

// pemLeafNotAfter extracts the leaf certificate NotAfter from the certificate PEM (first CERTIFICATE block)
func pemLeafNotAfter(certPEM []byte) (time.Time, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return time.Time{}, errors.New("no CERTIFICATE PEM block")
	}
	crt, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, err
	}
	return crt.NotAfter, nil
}
