package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"slices"
	"time"

	incus "github.com/lxc/incus/v7/client"
)

// Keypair holds a PEM-encoded certificate and its private key.
type Keypair struct {
	Cert []byte
	Key  []byte
}

// Authority is a certificate authority.
type Authority struct {
	Keypair

	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// NewAuthority generates a new certificate authority.
func NewAuthority(name string) (*Authority, error) {
	a := &Authority{}

	template, err := a.template(name)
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

// ProjectAuthority returns the certificate authority kept in an Incus project, creating it if needed.
func ProjectAuthority(client incus.InstanceServer, projectName string) (*Authority, error) {
	project, etag, err := client.GetProject(projectName)
	if err != nil {
		return nil, err
	}

	// The project configuration is available to all cluster members.
	if project.Config["user.pki.ca_cert"] != "" {
		return LoadAuthority([]byte(project.Config["user.pki.ca_cert"]), []byte(project.Config["user.pki.ca_key"]))
	}

	ca, err := NewAuthority("IncusOS deployment CA")
	if err != nil {
		return nil, err
	}

	project.Config["user.pki.ca_cert"] = string(ca.Cert)
	project.Config["user.pki.ca_key"] = string(ca.Key)

	err = client.UpdateProject(projectName, project.ProjectPut, etag)
	if err != nil {
		return nil, err
	}

	return ca, nil
}

// LoadAuthority loads an existing certificate authority.
func LoadAuthority(cert []byte, key []byte) (*Authority, error) {
	a := &Authority{Keypair: Keypair{Cert: cert, Key: key}}

	certBlock, _ := pem.Decode(cert)
	keyBlock, _ := pem.Decode(key)

	if certBlock == nil || keyBlock == nil {
		return nil, errors.New("invalid certificate authority")
	}

	var err error

	a.cert, err = x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, err
	}

	a.key, err = x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, err
	}

	return a, nil
}

// Issue generates a certificate signed by the authority, valid for the given names and addresses.
func (a *Authority) Issue(name string, server bool, sans ...string) (*Keypair, error) {
	template, err := a.template(name)
	if err != nil {
		return nil, err
	}

	template.KeyUsage = x509.KeyUsageDigitalSignature
	template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}

	// Servers may also connect to each other.
	if server {
		template.ExtKeyUsage = append(template.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
	}

	for _, san := range sans {
		ip := net.ParseIP(san)
		if ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, san)
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return nil, err
	}

	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, err
	}

	ret := &Keypair{Cert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}

	ret.Key, err = a.encodeKey(key)
	if err != nil {
		return nil, err
	}

	return ret, nil
}

// Covers reports whether a certificate was issued by the authority for all the given names and addresses.
func (a *Authority) Covers(cert []byte, sans ...string) bool {
	block, _ := pem.Decode(cert)
	if block == nil {
		return false
	}

	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false
	}

	err = parsed.CheckSignatureFrom(a.cert)
	if err != nil {
		return false
	}

	// Leave some time to replace it ahead of its expiry.
	if time.Now().AddDate(0, 3, 0).After(parsed.NotAfter) {
		return false
	}

	for _, san := range sans {
		ip := net.ParseIP(san)
		if ip != nil {
			if !slices.ContainsFunc(parsed.IPAddresses, ip.Equal) {
				return false
			}
		} else if !slices.Contains(parsed.DNSNames, san) {
			return false
		}
	}

	return true
}

// template returns the fields common to all certificates.
func (*Authority) template(name string) (*x509.Certificate, error) {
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
func (*Authority) encodeKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}

	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}
