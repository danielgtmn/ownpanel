package panel

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/netip"
	"slices"
	"time"

	"github.com/danielgtmn/ownpanel/internal/store"
)

// Certificates of databases reachable from outside (#240). The panel has
// its own certificate authority for them: one per panel, made the first
// time a database is exposed, its key sealed with databaseCAPurpose. Every
// exposed database gets a server certificate from it for the names a
// client uses (the panel's domain, the server's addresses), sealed with
// its key under databaseTLSPurpose. People give their clients the
// authority's certificate (GET /api/databases/{name}/ca.pem), so the
// clients check that they reach this server (sslmode=verify-full).
//
// Only the standard library: ECDSA P-256 keys, certificates for server
// authentication only. The reconcile loop makes a new server certificate
// databaseCertRenew before the old one ends, or when the names changed,
// and runs the database again with it.

const (
	// databaseCAPurpose is the purpose of the sealed key of the authority;
	// databaseTLSPurpose that of a database's sealed certificate and key.
	// Both are part of the stored format: never change them.
	databaseCAPurpose  = "ownpanel database ca"
	databaseTLSPurpose = "ownpanel database tls"
)

// Lifetimes; variables so tests can change them.
var (
	databaseCALife   = 20 * 365 * 24 * time.Hour
	databaseCertLife = 365 * 24 * time.Hour
	// databaseCertRenew: a certificate that ends within this is renewed.
	databaseCertRenew = 30 * 24 * time.Hour
)

// databaseCA is the authority, unsealed.
type databaseCA struct {
	PEM  string
	Cert *x509.Certificate
	Key  *ecdsa.PrivateKey
}

// databaseTLS is what is sealed per database: PEM of the certificate and
// of the key (stored format).
type databaseTLS struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

func randomSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

// newDatabaseCA makes an authority: its certificate (PEM) and key (DER).
func newDatabaseCA(now time.Time) (string, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return "", nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		// The serial makes the name of every panel's authority its own.
		Subject:               pkix.Name{CommonName: "ownpanel databases " + serial.Text(36)[:8], Organization: []string{"ownpanel"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(databaseCALife),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", nil, err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), keyDER, nil
}

// parseDatabaseCA reads an authority from its certificate and key.
func parseDatabaseCA(certPEM string, keyDER []byte) (databaseCA, error) {
	b, _ := pem.Decode([]byte(certPEM))
	if b == nil {
		return databaseCA{}, errors.New("the authority's certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return databaseCA{}, err
	}
	key, err := x509.ParseECPrivateKey(keyDER)
	if err != nil {
		return databaseCA{}, err
	}
	if !key.PublicKey.Equal(cert.PublicKey) {
		return databaseCA{}, errors.New("the authority's key does not belong to its certificate")
	}
	return databaseCA{PEM: certPEM, Cert: cert, Key: key}, nil
}

// errDatabaseCAUnreadable: the authority's key cannot be unsealed.
const errDatabaseCAUnreadable = "the certificate authority of databases cannot be read (the server's secret key has changed or it is damaged)"

// databaseAuthority returns the panel's authority. With create, one is
// made when there is none; otherwise NotFound.
func (s *Service) databaseAuthority(ctx context.Context, create bool) (databaseCA, error) {
	if s.secrets == nil {
		return databaseCA{}, errorf(Internal, "no secret key configured; databases cannot be reached from outside")
	}
	s.dbCA.Lock()
	defer s.dbCA.Unlock()
	cert, sealed, err := s.store.DatabaseCA(ctx)
	switch {
	case errors.Is(err, store.ErrNotFound) && create:
		certPEM, keyDER, err := newDatabaseCA(time.Now())
		if err != nil {
			return databaseCA{}, newError(Internal, err)
		}
		if err := s.store.PutDatabaseCA(ctx, certPEM, s.secrets.Seal(keyDER, databaseCAPurpose)); err != nil {
			return databaseCA{}, storeError(err)
		}
		return parseDatabaseCA(certPEM, keyDER)
	case errors.Is(err, store.ErrNotFound):
		return databaseCA{}, errorf(NotFound, "no database has been reachable from outside yet")
	case err != nil:
		return databaseCA{}, storeError(err)
	}
	keyDER, err := s.secrets.Open(sealed, databaseCAPurpose)
	if err != nil {
		return databaseCA{}, errorf(Conflict, "%s", errDatabaseCAUnreadable)
	}
	ca, err := parseDatabaseCA(cert, keyDER)
	if err != nil {
		return databaseCA{}, errorf(Conflict, "%s", errDatabaseCAUnreadable)
	}
	return ca, nil
}

// databaseCertNames are the names a client reaches this server by: the
// panel's domain, the server's configured addresses and those found on its
// network interfaces. In this order; the first is the one shown.
func (s *Service) databaseCertNames() []string {
	out := s.databaseFixedNames()
	add := func(v string) {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	detected := s.detected()
	// Public addresses before private ones.
	slices.SortStableFunc(detected, func(a, b netip.Addr) int {
		switch pa, pb := isPublicUnicast(a), isPublicUnicast(b); {
		case pa && !pb:
			return -1
		case pb && !pa:
			return 1
		}
		return 0
	})
	for _, ip := range detected {
		add(ip.Unmap().WithZone("").String())
	}
	return out
}

// databaseFixedNames are the names a certificate must keep: the panel's
// domain and the configured addresses. Addresses found on the network
// interfaces come and go (temporary IPv6 addresses), so a certificate is
// not made again only because they changed.
func (s *Service) databaseFixedNames() []string {
	var out []string
	if d := s.PanelDomain(); d != "" {
		out = append(out, d)
	}
	for _, ip := range s.effectiveServerIPs() {
		if v := ip.Unmap().WithZone("").String(); !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// issueDatabaseCert makes a server certificate for a database, valid for
// names (domains and addresses), and its key, in PEM.
func issueDatabaseCert(ca databaseCA, name string, names []string, now time.Time) (databaseTLS, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return databaseTLS{}, err
	}
	serial, err := randomSerial()
	if err != nil {
		return databaseTLS{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name, Organization: []string{"ownpanel"}},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(databaseCertLife),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if tmpl.NotAfter.After(ca.Cert.NotAfter) {
		tmpl.NotAfter = ca.Cert.NotAfter
	}
	for _, n := range names {
		if ip, err := netip.ParseAddr(n); err == nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip.AsSlice())
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &key.PublicKey, ca.Key)
	if err != nil {
		return databaseTLS{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return databaseTLS{}, err
	}
	return databaseTLS{
		Cert: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Key:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
	}, nil
}

// certNames are the names a certificate is valid for, as databaseCertNames
// gives them.
func certNames(c *x509.Certificate) []string {
	out := slices.Clone(c.DNSNames)
	for _, ip := range c.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); ok {
			out = append(out, a.Unmap().String())
		}
	}
	return out
}

// databaseCertCurrent tells whether t is a certificate of ca that is
// valid for at least names for longer than databaseCertRenew from now. A
// name it has beyond them (an earlier domain) goes with the next renewal.
func databaseCertCurrent(t databaseTLS, ca databaseCA, names []string, now time.Time) bool {
	if _, err := tls.X509KeyPair([]byte(t.Cert), []byte(t.Key)); err != nil {
		return false
	}
	b, _ := pem.Decode([]byte(t.Cert))
	if b == nil {
		return false
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil || c.CheckSignatureFrom(ca.Cert) != nil || !bytes.Equal(c.RawIssuer, ca.Cert.RawSubject) {
		return false
	}
	if now.Add(databaseCertRenew).After(c.NotAfter) {
		return false
	}
	have := certNames(c)
	for _, n := range names {
		if !slices.Contains(have, n) {
			return false
		}
	}
	return true
}

func (s *Service) sealDatabaseTLS(t databaseTLS) ([]byte, error) {
	if s.secrets == nil {
		return nil, errorf(Internal, "no secret key configured; a certificate cannot be stored")
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return nil, newError(Internal, err)
	}
	return s.secrets.Seal(raw, databaseTLSPurpose), nil
}

// errDatabaseTLSUnreadable says why an exposed database cannot run.
const errDatabaseTLSUnreadable = "the certificate of the database cannot be read (the server's secret key has changed or it is damaged); turn reaching it from outside off and on again"

func (s *Service) openDatabaseTLS(sealed []byte) (databaseTLS, error) {
	if s.secrets == nil || len(sealed) == 0 {
		return databaseTLS{}, errorf(Conflict, "%s", errDatabaseTLSUnreadable)
	}
	raw, err := s.secrets.Open(sealed, databaseTLSPurpose)
	if err != nil {
		return databaseTLS{}, errorf(Conflict, "%s", errDatabaseTLSUnreadable)
	}
	var t databaseTLS
	if err := json.Unmarshal(raw, &t); err != nil || t.Cert == "" || t.Key == "" {
		return databaseTLS{}, errorf(Conflict, "%s", errDatabaseTLSUnreadable)
	}
	return t, nil
}

// databaseCertFor returns the certificate an exposed database should run
// with: the one it has while it is current, otherwise a new one. The bool
// is true when it is new.
func (s *Service) databaseCertFor(ctx context.Context, d store.Database, now time.Time) (databaseTLS, bool, error) {
	ca, err := s.databaseAuthority(ctx, true)
	if err != nil {
		return databaseTLS{}, false, err
	}
	names := s.databaseCertNames()
	if len(d.TLS) > 0 {
		if t, err := s.openDatabaseTLS(d.TLS); err == nil && databaseCertCurrent(t, ca, s.databaseFixedNames(), now) {
			return t, false, nil
		}
	}
	t, err := issueDatabaseCert(ca, d.Name, names, now)
	if err != nil {
		return databaseTLS{}, false, newError(Internal, err)
	}
	return t, true, nil
}
