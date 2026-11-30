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
	"log/slog"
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
	// databaseCANext: an authority that ends within this gets its
	// successor, handed out with it; databaseCASwitch: within this the
	// successor signs. The year between is the time people have to
	// download it again. databaseCANotice: how long a replaced authority
	// is pointed out.
	databaseCANext   = 2 * 365 * 24 * time.Hour
	databaseCASwitch = 365 * 24 * time.Hour
	databaseCANotice = 90 * 24 * time.Hour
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
const errDatabaseCAUnreadable = "the certificate authority of databases cannot be read (the server's secret key has changed or it is damaged); " +
	"turn reaching a database from outside on again (or change its allowed networks) to make a new one, then download it again for every database reachable from outside"

// caMode says what databaseAuthority may do.
type caMode int

const (
	// caCreate makes an authority when there is none.
	caCreate caMode = iota
	// caReplace also makes a new one in place of one whose key cannot be
	// unsealed (a new secret key): someone turns exposing on.
	caReplace
)

// databaseCACache is the authority as last unsealed, for the reconcile
// loop; key is what it was read from.
type databaseCACache struct {
	key string
	ca  databaseCA
}

// openDatabaseCA unseals the authority that signs. The caller holds
// s.dbCA.
func (s *Service) openDatabaseCA(row store.DatabaseCA) (databaseCA, error) {
	key := row.Cert + "\x00" + string(row.Key)
	if s.dbCACache.key == key {
		return s.dbCACache.ca, nil
	}
	keyDER, err := s.secrets.Open(row.Key, databaseCAPurpose)
	if err != nil {
		return databaseCA{}, errorf(Conflict, "%s", errDatabaseCAUnreadable)
	}
	ca, err := parseDatabaseCA(row.Cert, keyDER)
	if err != nil {
		return databaseCA{}, errorf(Conflict, "%s", errDatabaseCAUnreadable)
	}
	s.dbCACache = databaseCACache{key: key, ca: ca}
	return ca, nil
}

// newSealedDatabaseCA makes an authority, its key sealed.
func (s *Service) newSealedDatabaseCA(now time.Time) (string, []byte, error) {
	certPEM, keyDER, err := newDatabaseCA(now)
	if err != nil {
		return "", nil, newError(Internal, err)
	}
	return certPEM, s.secrets.Seal(keyDER, databaseCAPurpose), nil
}

// databaseAuthority returns the authority that signs the certificates of
// databases, made when there is none. It renews it ahead of its end: a
// databaseCANext before, the next one is made and handed out with it
// (databaseCABundle), so clients that download it again trust both; a
// databaseCASwitch before, the next one signs and the reconcile loop
// gives every exposed database a certificate from it. With caReplace an
// authority whose key cannot be unsealed is replaced by a new one.
func (s *Service) databaseAuthority(ctx context.Context, mode caMode) (databaseCA, error) {
	if s.secrets == nil {
		return databaseCA{}, errorf(Internal, "no secret key configured; databases cannot be reached from outside")
	}
	s.dbCA.Lock()
	defer s.dbCA.Unlock()
	now := time.Now()
	row, err := s.store.DatabaseCA(ctx)
	switch {
	case errors.Is(err, store.ErrNotFound):
		certPEM, sealed, err := s.newSealedDatabaseCA(now)
		if err != nil {
			return databaseCA{}, err
		}
		row = store.DatabaseCA{Cert: certPEM, Key: sealed}
		if err := s.store.PutDatabaseCA(ctx, row); err != nil {
			return databaseCA{}, storeError(err)
		}
		return s.openDatabaseCA(row)
	case err != nil:
		return databaseCA{}, storeError(err)
	}
	ca, err := s.openDatabaseCA(row)
	if err != nil {
		if mode != caReplace {
			return databaseCA{}, err
		}
		certPEM, sealed, nerr := s.newSealedDatabaseCA(now)
		if nerr != nil {
			return databaseCA{}, nerr
		}
		next := store.DatabaseCA{Cert: certPEM, Key: sealed, ChangedAt: now}
		if err := s.store.ReplaceDatabaseCA(ctx, row.Cert, next); err != nil {
			return databaseCA{}, storeError(err)
		}
		slog.Warn("the certificate authority of databases could not be read and was replaced; clients need the new one")
		return s.openDatabaseCA(next)
	}
	switch {
	case row.Next != "" && now.Add(databaseCASwitch).After(ca.Cert.NotAfter):
		// The next one signs from now on.
		next := store.DatabaseCA{Cert: row.Next, Key: row.NextKey, ChangedAt: now}
		nca, err := s.openDatabaseCA(next)
		if err != nil {
			return databaseCA{}, err
		}
		if err := s.store.ReplaceDatabaseCA(ctx, row.Cert, next); err != nil {
			return databaseCA{}, storeError(err)
		}
		slog.Info("the renewed certificate authority of databases signs from now on")
		return nca, nil
	case row.Next == "" && now.Add(databaseCANext).After(ca.Cert.NotAfter):
		certPEM, sealed, err := s.newSealedDatabaseCA(now)
		if err != nil {
			return databaseCA{}, err
		}
		row.Next, row.NextKey = certPEM, sealed
		if err := s.store.ReplaceDatabaseCA(ctx, row.Cert, row); err != nil {
			return databaseCA{}, storeError(err)
		}
		slog.Info("the certificate authority of databases ends in a while; its successor was made")
	}
	return ca, nil
}

// databaseCABundle is what clients check exposed databases against: the
// authority that signs and, while it is being renewed, the next one.
func databaseCABundle(row store.DatabaseCA) string {
	return row.Cert + row.Next
}

// databaseCANoticeFor tells people about a renewal or replacement of the
// authority they have to download again for ("" when there is none).
func databaseCANoticeFor(row store.DatabaseCA, now time.Time) string {
	if row.Next != "" {
		if b, _ := pem.Decode([]byte(row.Cert)); b != nil {
			if c, err := x509.ParseCertificate(b.Bytes); err == nil {
				return "The certificate authority is renewed on " + c.NotAfter.Add(-databaseCASwitch).UTC().Format("2 January 2006") +
					". Download it again before then where you connect from; the new file works before and after."
			}
		}
	}
	if !row.ChangedAt.IsZero() && now.Before(row.ChangedAt.Add(databaseCANotice)) {
		return "The certificate authority was replaced on " + row.ChangedAt.UTC().Format("2 January 2006") +
			". Download it again where you connect from; connections checked against the old one are refused."
	}
	return ""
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
// is true when it is new. Checking a current one is cheap: the authority
// is cached and the network interfaces are only read for a new one.
func (s *Service) databaseCertFor(ctx context.Context, d store.Database, now time.Time, mode caMode) (databaseTLS, bool, error) {
	ca, err := s.databaseAuthority(ctx, mode)
	if err != nil {
		return databaseTLS{}, false, err
	}
	fixed := s.databaseFixedNames()
	if len(d.TLS) > 0 {
		if t, err := s.openDatabaseTLS(d.TLS); err == nil && databaseCertCurrent(t, ca, fixed, now) {
			return t, false, nil
		}
	}
	names := s.databaseCertNames()
	if len(names) == 0 {
		return databaseTLS{}, false, errorf(Conflict, "%s", errNoServerNames)
	}
	t, err := issueDatabaseCert(ca, d.Name, names, now)
	if err != nil {
		return databaseTLS{}, false, newError(Internal, err)
	}
	// A certificate that is not current at once would be made again on
	// every pass (an authority at its end): refuse instead.
	if !databaseCertCurrent(t, ca, fixed, now) {
		return databaseTLS{}, false, errorf(Conflict, "the certificate authority of databases ends too soon to sign a certificate")
	}
	return t, true, nil
}

// errNoServerNames: a certificate would name nothing clients reach.
const errNoServerNames = "the panel knows no domain or address of this server to put in the database's certificate; " +
	"set the panel's domain or the server's addresses in the settings first"
