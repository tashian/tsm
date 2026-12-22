// Package awsra gets AWS sessions from IAM Roles Anywhere with a certificate
// whose private key is in this Mac's Secure Enclave.
package awsra

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"time"
)

// Issue makes a single-use CA and has it sign one certificate for the given
// public key (PKIX DER). The CA's private key exists only in this call, so
// nobody can use the trust anchor to issue a second certificate.
func Issue(publicKeyDER []byte, commonName string, days int, now time.Time) (caPEM, leafPEM string, err error) {
	pub, err := x509.ParsePKIXPublicKey(publicKeyDER)
	if err != nil {
		return "", "", fmt.Errorf("parse device public key: %w", err)
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	notBefore := now.Add(-time.Hour) // tolerate clock skew
	notAfter := now.AddDate(0, 0, days)

	caSerial, err := newSerial()
	if err != nil {
		return "", "", err
	}
	ca := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: commonName + " CA"},
		NotBefore:             notBefore,
		NotAfter:              notAfter.AddDate(0, 0, 1),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caKey.Public(), caKey)
	if err != nil {
		return "", "", fmt.Errorf("create CA certificate: %w", err)
	}
	if ca, err = x509.ParseCertificate(caDER); err != nil {
		return "", "", err
	}

	leafSerial, err := newSerial()
	if err != nil {
		return "", "", err
	}
	leaf := &x509.Certificate{
		SerialNumber:          leafSerial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, pub, caKey)
	if err != nil {
		return "", "", fmt.Errorf("create device certificate: %w", err)
	}
	return encodePEM(caDER), encodePEM(leafDER), nil
}

func newSerial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	return n.Add(n, big.NewInt(1)), nil
}

func encodePEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func parsePEM(s string) (*x509.Certificate, error) {
	block, _ := pem.Decode([]byte(s))
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("no certificate found")
	}
	return x509.ParseCertificate(block.Bytes)
}
