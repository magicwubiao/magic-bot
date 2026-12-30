package sso

import (
	"bytes"
	"compress/flate"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"io"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
)

func testCert(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "test-idp"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return key, string(certPEM)
}

func TestBuildSAMLRequest(t *testing.T) {
	cfg := config.SAMLConfig{IdPSSOURL: "https://idp.example.com/sso"}
	u, err := BuildSAMLRequest(cfg, "https://sp.example.com/metadata", "https://sp.example.com/acs", "_req1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(u)
	if err != nil {
		t.Fatal(err)
	}
	raw := parsed.Query().Get("SAMLRequest")
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	inflated, err := io.ReadAll(flate.NewReader(bytes.NewReader(decoded)))
	if err != nil {
		t.Fatal(err)
	}
	xml := string(inflated)
	for _, want := range []string{"AuthnRequest", `ID="_req1"`, "AssertionConsumerServiceURL=\"https://sp.example.com/acs\"", "<saml:Issuer>https://sp.example.com/metadata</saml:Issuer>"} {
		if !strings.Contains(xml, want) {
			t.Errorf("AuthnRequest missing %q: %s", want, xml)
		}
	}
}

func TestParseSAMLResponseSignedAssertion(t *testing.T) {
	key, certPEM := testCert(t)
	cfg := config.SAMLConfig{Enabled: true, IdPSSOURL: "https://idp.example.com/sso", IdPEntityID: "https://idp.example.com", IdPCertificate: certPEM}
	now := time.Now().UTC()

	assertion := `<saml:Assertion xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="_a1" Version="2.0" IssueInstant="` + now.Format(time.RFC3339) + `">` +
		`<saml:Issuer>https://idp.example.com</saml:Issuer>` +
		`<saml:Subject><saml:NameID Format="urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress">alice@example.com</saml:NameID></saml:Subject>` +
		`<saml:Conditions NotBefore="` + now.Add(-time.Minute).Format(time.RFC3339) + `" NotOnOrAfter="` + now.Add(time.Minute).Format(time.RFC3339) + `"><saml:AudienceRestriction><saml:Audience>https://sp.example.com/api/auth/saml/metadata</saml:Audience></saml:AudienceRestriction></saml:Conditions>` +
		`<saml:AttributeStatement><saml:Attribute Name="email"><saml:AttributeValue>alice@example.com</saml:AttributeValue></saml:Attribute><saml:Attribute Name="displayName"><saml:AttributeValue>Alice</saml:AttributeValue></saml:Attribute></saml:AttributeStatement>` +
		`</saml:Assertion>`

	// Digest the assertion as it appears without the Signature element.
	doc0, err := parseSAMLXML([]byte(assertion))
	if err != nil {
		t.Fatal(err)
	}
	canon := doc0.canonicalize(c14nOpts{})
	sum := sha256.Sum256([]byte(canon))
	digest := base64.StdEncoding.EncodeToString(sum[:])

	signedInfo := `<ds:SignedInfo xmlns:ds="http://www.w3.org/2000/09/xmldsig#">` +
		`<ds:CanonicalizationMethod Algorithm="http://www.w3.org/2001/10/xml-exc-c14n#"/>` +
		`<ds:SignatureMethod Algorithm="http://www.w3.org/2001/04/xmldsig-more#rsa-sha256"/>` +
		`<ds:Reference URI="#_a1"><ds:Transforms><ds:Transform Algorithm="http://www.w3.org/2000/09/xmldsig#enveloped-signature"/></ds:Transforms>` +
		`<ds:DigestMethod Algorithm="http://www.w3.org/2001/04/xmlenc#sha256"/><ds:DigestValue>` + digest + `</ds:DigestValue></ds:Reference></ds:SignedInfo>`

	siDoc, err := parseSAMLXML([]byte(signedInfo))
	if err != nil {
		t.Fatal(err)
	}
	siCanon := siDoc.canonicalize(c14nOpts{})
	siHash := sha256.Sum256([]byte(siCanon))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, siHash[:])
	if err != nil {
		t.Fatal(err)
	}
	signature := `<ds:Signature xmlns:ds="http://www.w3.org/2000/09/xmldsig#">` + signedInfo + `<ds:SignatureValue>` + base64.StdEncoding.EncodeToString(sig) + `</ds:SignatureValue></ds:Signature>`

	// Insert the signature after the Issuer inside the assertion.
	signedAssertion := strings.Replace(assertion, `</saml:Issuer>`, `</saml:Issuer>`+signature, 1)
	response := `<samlp:Response xmlns:samlp="urn:oasis:names:tc:SAML:2.0:protocol" xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="_r1" Version="2.0" IssueInstant="` + now.Format(time.RFC3339) + `">` +
		`<saml:Issuer>https://idp.example.com</saml:Issuer>` +
		`<samlp:Status><samlp:StatusCode Value="urn:oasis:names:tc:SAML:2.0:status:Success"/></samlp:Status>` +
		signedAssertion + `</samlp:Response>`

	ident, err := ParseSAMLResponse(cfg, "https://sp.example.com/api/auth/saml/metadata", "https://sp.example.com/api/auth/saml/acs", []byte(response), now)
	if err != nil {
		t.Fatalf("ParseSAMLResponse: %v", err)
	}
	if ident.Email != "alice@example.com" || ident.Name != "Alice" {
		t.Fatalf("identity = %+v", ident)
	}

	// Tampering with the signed assertion must fail.
	tampered := strings.Replace(response, "Alice", "Mallory", 1)
	if _, err := ParseSAMLResponse(cfg, "https://sp.example.com/api/auth/saml/metadata", "https://sp.example.com/api/auth/saml/acs", []byte(tampered), now); err == nil {
		t.Fatal("tampered assertion should be rejected")
	}
	// Expired assertion must fail.
	expired := strings.Replace(response, now.Add(time.Minute).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339), 1)
	if _, err := ParseSAMLResponse(cfg, "https://sp.example.com/api/auth/saml/metadata", "https://sp.example.com/api/auth/saml/acs", []byte(expired), now); err == nil {
		t.Fatal("expired assertion should be rejected")
	}
}
