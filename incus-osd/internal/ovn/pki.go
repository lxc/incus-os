package ovn

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"time"
)

// keypair holds a PEM-encoded certificate and its private key.
type keypair struct {
	Cert []byte
	Key  []byte
}

// authority is the certificate authority of an OVN cluster.
type authority struct {
	keypair

	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// newAuthority generates a new certificate authority.
func newAuthority() (*authority, error) {
	a := &authority{}

	template, err := a.template("OVN CA")
	if err != nil {
		return nil, err
	}

	template.IsCA = true
	template.BasicConstraintsValid = true
	template.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign

	a.key, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return nil, err
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &a.key.PublicKey, a.key)
	if err != nil {
		return nil, err
	}

	a.cert, err = x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}

	a.Cert = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	a.Key, err = a.encodeKey(a.key)
	if err != nil {
		return nil, err
	}

	return a, nil
}

// issue generates a certificate signed by the authority.
func (a *authority) issue(name string, server bool) (*keypair, error) {
	template, err := a.template(name)
	if err != nil {
		return nil, err
	}

	template.KeyUsage = x509.KeyUsageDigitalSignature
	template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}

	// Servers also connect to each other.
	if server {
		template.ExtKeyUsage = append(template.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
		template.DNSNames = []string{name}
	}

	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return nil, err
	}

	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, err
	}

	ret := &keypair{Cert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}

	ret.Key, err = a.encodeKey(key)
	if err != nil {
		return nil, err
	}

	return ret, nil
}

// template returns the fields common to all certificates.
func (*authority) template(name string) (*x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}

	return &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{Organization: []string{"IncusOS"}, CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
	}, nil
}

// encodeKey returns the PEM encoding of a private key.
func (*authority) encodeKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}

	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}
