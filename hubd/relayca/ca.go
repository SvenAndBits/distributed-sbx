// Package relayca owns the hub's independent relay and guest certificate authorities.
package relayca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"
)

const (
	// MaxHostLength reserves two declared-name labels and their dots in DNS.
	MaxHostLength = 171
	LeafValidity  = 90 * 24 * time.Hour
	clockSkew     = 5 * time.Minute
	rootYears     = 10
)

// Authority holds private material only inside hubd. It is never a wire type.
type Authority struct {
	CertificatePEM []byte
	PrivateKeyPEM  []byte
	Certificate    *x509.Certificate
	key            *ecdsa.PrivateKey
	host           string
}

func New(host, purpose string, now time.Time) (*Authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate %s CA key: %w", purpose, err)
	}
	serial, err := serialNumber()
	if err != nil {
		return nil, err
	}
	certificate := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Distributed " + purpose + " CA"},
		NotBefore:    now.Add(-clockSkew), NotAfter: now.AddDate(rootYears, 0, 0),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{"." + host},
		ExcludedIPRanges: []*net.IPNet{
			{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)},
			{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)},
		},
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("sign %s CA: %w", purpose, err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encode %s CA key: %w", purpose, err)
	}
	return Load(host, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), now)
}

// Load refuses corrupt, expired or differently constrained roots instead of
// silently generating replacements for certificates an operator has trusted.
func Load(host string, certificate, private []byte, now time.Time) (*Authority, error) {
	pair, err := tls.X509KeyPair(certificate, private)
	if err != nil {
		return nil, fmt.Errorf("load relay authority: %w", err)
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("relay authority requires an ECDSA private key")
	}
	cert := pair.Leaf
	// Defend the installed trust boundary, including a mistakenly substituted CA.
	if !cert.IsCA || !cert.BasicConstraintsValid || !cert.MaxPathLenZero || !cert.PermittedDNSDomainsCritical ||
		len(cert.PermittedDNSDomains) != 1 || cert.PermittedDNSDomains[0] != "."+host ||
		len(cert.ExcludedIPRanges) != 2 || cert.ExcludedIPRanges[0].String() != "0.0.0.0/0" || cert.ExcludedIPRanges[1].String() != "::/0" {
		return nil, errors.New("relay authority constraints do not match the accepted relay host")
	}
	if now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
		return nil, errors.New("relay authority is outside its validity period; repair its trust configuration")
	}
	if err := cert.CheckSignatureFrom(cert); err != nil {
		return nil, fmt.Errorf("verify relay root signature: %w", err)
	}
	return &Authority{CertificatePEM: certificate, PrivateKeyPEM: private, Certificate: cert, key: key, host: host}, nil
}

// Issue signs one topic's SAN wildcard. The caller checks that the topic exists
// and is sandboxed; this boundary independently refuses other name shapes.
func (a *Authority) Issue(topicLabel string, now time.Time) (*tls.Certificate, error) {
	if len(topicLabel) != 17 || topicLabel[0] != 't' {
		return nil, errors.New("relay leaf requires a topic DNS label")
	}
	for _, c := range topicLabel[1:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return nil, errors.New("relay leaf requires a topic DNS label")
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate relay leaf key: %w", err)
	}
	serial, err := serialNumber()
	if err != nil {
		return nil, err
	}
	expires := now.Add(LeafValidity)
	// Never issue a leaf whose advertised lifetime exceeds its trusted root.
	if expires.After(a.Certificate.NotAfter) {
		expires = a.Certificate.NotAfter
	}
	if !now.Before(expires) {
		return nil, errors.New("relay authority has expired")
	}
	leaf := &x509.Certificate{
		SerialNumber: serial, DNSNames: []string{"*." + topicLabel + "." + a.host},
		NotBefore: now.Add(-clockSkew), NotAfter: expires,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, a.Certificate, &key.PublicKey, a.key)
	if err != nil {
		return nil, fmt.Errorf("sign relay leaf: %w", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse signed relay leaf: %w", err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}, nil
}

func serialNumber() (*big.Int, error) {
	// Positive random 128-bit serials stay below the X.509 20-byte limit.
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}
	return n.Add(n, big.NewInt(1)), nil
}
