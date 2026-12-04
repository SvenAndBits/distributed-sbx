package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
)

// RelayAuthorities initializes both roots in one transaction, or loads the
// existing encrypted pair. Desired startup edits never rotate installed roots.
func (s *Store) RelayAuthorities(ctx context.Context, host string) (*relayca.Authority, *relayca.Authority, error) {
	if host == "" {
		return nil, nil, errors.New("relay authority requires an accepted DNS hostname")
	}
	pair, err := writeValue(ctx, s, "RelayAuthorities", func(tx *sql.Tx) (relayAuthorityPair, error) {
		var err error
		var storedHost, relayCert, relayKey, guestCert, guestKey string
		if err := tx.QueryRowContext(ctx, "SELECT host, relay_certificate, relay_key, guest_certificate, guest_key FROM relay_authorities WHERE id=1").Scan(&storedHost, &relayCert, &relayKey, &guestCert, &guestKey); err != nil {
			return relayAuthorityPair{}, fmt.Errorf("read relay authorities: %w", err)
		}
		// Go state: each run generates or loads its own pair; only the committed run's pair is returned.
		var browser, guest *relayca.Authority
		// The migration's entirely empty singleton is the only uninitialized state.
		if storedHost == "" && relayCert == "" && relayKey == "" && guestCert == "" && guestKey == "" {
			if s.cipher == nil {
				return relayAuthorityPair{}, ErrSecretsUnavailable
			}
			browser, err = relayca.New(host, "relay", s.now())
			if err != nil {
				return relayAuthorityPair{}, fmt.Errorf("create relay CA: %w", err)
			}
			guest, err = relayca.New(host, "guest", s.now())
			if err != nil {
				return relayAuthorityPair{}, fmt.Errorf("create guest CA: %w", err)
			}
			relayKey, err = s.encryptSecret(string(browser.PrivateKeyPEM))
			if err != nil {
				return relayAuthorityPair{}, err
			}
			guestKey, err = s.encryptSecret(string(guest.PrivateKeyPEM))
			if err != nil {
				return relayAuthorityPair{}, err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE relay_authorities SET host=?, relay_certificate=?, relay_key=?, guest_certificate=?, guest_key=? WHERE id=1", host, string(browser.CertificatePEM), relayKey, string(guest.CertificatePEM), guestKey); err != nil {
				return relayAuthorityPair{}, fmt.Errorf("persist relay authorities: %w", err)
			}
		} else {
			if storedHost != host || relayKey == "" || guestKey == "" {
				return relayAuthorityPair{}, errors.New("relay authorities require configuration repair; accepted host or key material does not match")
			}
			raw, _, err := s.decryptSecret(relayKey)
			if err != nil {
				return relayAuthorityPair{}, err
			}
			browser, err = relayca.Load(host, []byte(relayCert), []byte(raw), s.now())
			if err != nil {
				return relayAuthorityPair{}, fmt.Errorf("load relay CA: %w", err)
			}
			raw, _, err = s.decryptSecret(guestKey)
			if err != nil {
				return relayAuthorityPair{}, err
			}
			guest, err = relayca.Load(host, []byte(guestCert), []byte(raw), s.now())
			if err != nil {
				return relayAuthorityPair{}, fmt.Errorf("load guest CA: %w", err)
			}
		}
		return relayAuthorityPair{browser: browser, guest: guest}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return pair.browser, pair.guest, nil
}

// relayAuthorityPair carries RelayAuthorities' two roots out of its write body.
type relayAuthorityPair struct {
	browser, guest *relayca.Authority
}

// RelayCertificate reads only the public browser root; the guest CA and both
// private keys are absent from this query even when secrets are unavailable.
func (s *Store) RelayCertificate(ctx context.Context) ([]byte, error) {
	var certificate string
	if err := s.readers.QueryRowContext(ctx, "SELECT relay_certificate FROM relay_authorities WHERE id=1").Scan(&certificate); err != nil {
		return nil, fmt.Errorf("read public relay certificate: %w", err)
	}
	return []byte(certificate), nil
}
