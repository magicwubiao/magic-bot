package sso

import (
	"bytes"
	"compress/flate"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
)

// SAMLIdentity is the authenticated user extracted from a SAML assertion.
type SAMLIdentity struct {
	Subject string
	Email   string
	Name    string
	Issuer  string
}

const (
	statusOK = "urn:oasis:names:tc:SAML:2.0:status:Success"
)

// SAMLEnabled reports whether SAML login is configured.
func SAMLEnabled(cfg config.SAMLConfig) bool {
	return cfg.Enabled && strings.TrimSpace(cfg.IdPSSOURL) != "" && strings.TrimSpace(cfg.IdPCertificate) != ""
}

func newSAMLID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("_%d", time.Now().UnixNano())
	}
	return "_" + hex.EncodeToString(b[:])
}

// SAMLEntityID returns the SP entity id for the configured public base URL.
func SAMLEntityID(cfg config.SAMLConfig, publicBase string) string {
	if e := strings.TrimSpace(cfg.EntityID); e != "" {
		return e
	}
	return strings.TrimRight(publicBase, "/") + "/api/auth/saml/metadata"
}

// SAMLACSURL returns the assertion consumer service URL.
func SAMLACSURL(cfg config.SAMLConfig, publicBase string) string {
	if a := strings.TrimSpace(cfg.ACSURL); a != "" {
		return a
	}
	return strings.TrimRight(publicBase, "/") + "/api/auth/saml/acs"
}

// BuildSAMLRequest builds an HTTP-Redirect binding AuthnRequest URL.
func BuildSAMLRequest(cfg config.SAMLConfig, entityID, acsURL, requestID string, now time.Time) (string, error) {
	if strings.TrimSpace(cfg.IdPSSOURL) == "" {
		return "", errors.New("saml: idp_sso_url is required")
	}
	if requestID == "" {
		requestID = newSAMLID()
	}
	var b strings.Builder
	b.WriteString(`<samlp:AuthnRequest xmlns:samlp="urn:oasis:names:tc:SAML:2.0:protocol" xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion"`)
	fmt.Fprintf(&b, ` ID="%s" Version="2.0" IssueInstant="%s" Destination="%s" ProtocolBinding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST" AssertionConsumerServiceURL="%s"`,
		xmlAttrEscape(requestID), now.UTC().Format("2006-01-02T15:04:05Z"), xmlAttrEscape(cfg.IdPSSOURL), xmlAttrEscape(acsURL))
	b.WriteString(`>`)
	fmt.Fprintf(&b, `<saml:Issuer>%s</saml:Issuer>`, xmlTextEscape(entityID))
	if f := strings.TrimSpace(cfg.NameIDFormat); f != "" {
		fmt.Fprintf(&b, `<samlp:NameIDPolicy Format="%s" AllowCreate="true"/>`, xmlAttrEscape(f))
	} else {
		b.WriteString(`<samlp:NameIDPolicy AllowCreate="true"/>`)
	}
	b.WriteString(`</samlp:AuthnRequest>`)
	var deflated bytes.Buffer
	fw, err := flate.NewWriter(&deflated, flate.DefaultCompression)
	if err != nil {
		return "", err
	}
	if _, err := fw.Write([]byte(b.String())); err != nil {
		return "", err
	}
	if err := fw.Close(); err != nil {
		return "", err
	}
	encoded := base64.StdEncoding.EncodeToString(deflated.Bytes())
	u, err := url.Parse(cfg.IdPSSOURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("SAMLRequest", encoded)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func xmlAttrEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func xmlTextEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// SAMLMetadata returns the SP metadata XML for IdP configuration.
func SAMLMetadata(cfg config.SAMLConfig, entityID, acsURL string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<md:EntityDescriptor xmlns:md="urn:oasis:names:tc:SAML:2.0:metadata" entityID="%s">
  <md:SPSSODescriptor AuthnRequestsSigned="false" WantAssertionsSigned="true" protocolSupportEnumeration="urn:oasis:names:tc:SAML:2.0:protocol">
    <md:NameIDFormat>urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress</md:NameIDFormat>
    <md:AssertionConsumerService Binding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST" Location="%s" index="0" isDefault="true"/>
  </md:SPSSODescriptor>
</md:EntityDescriptor>`, xmlAttrEscape(entityID), xmlAttrEscape(acsURL))
}

// --- XML DOM -----------------------------------------------------------------

type samlNode struct {
	Prefix   string
	Local    string
	Attrs    []samlAttr
	NSDecls  []samlNSDecl
	Children []*samlNode
	Text     string

	// ParentScope holds the namespace prefixes in scope at the parent, used
	// for exclusive canonicalization of subtrees (e.g. SignedInfo).
	ParentScope map[string]string
}

type samlAttr struct {
	Prefix string
	Local  string
	Value  string
}

type samlNSDecl struct {
	Prefix string
	URI    string
}

// parseSAMLXML builds a lightweight DOM using RawToken so original prefixes
// and namespace declarations are preserved for canonicalization.
func parseSAMLXML(data []byte) (*samlNode, error) {
	if len(data) > 4<<20 {
		return nil, errors.New("saml: response too large")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	var root *samlNode
	var stack []*samlNode
	for {
		tok, err := dec.RawToken()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("saml: parse xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			parentScope := map[string]string{}
			if len(stack) > 0 {
				ps := stack[len(stack)-1]
				// Reconstruct the parent's full scope from its ParentScope+NSDecls.
				for k, v := range ps.ParentScope {
					parentScope[k] = v
				}
				for _, d := range ps.NSDecls {
					parentScope[d.Prefix] = d.URI
				}
			}
			n := &samlNode{Prefix: t.Name.Space, Local: t.Name.Local, ParentScope: parentScope}
			for _, a := range t.Attr {
				switch {
				case a.Name.Space == "xmlns":
					n.NSDecls = append(n.NSDecls, samlNSDecl{Prefix: a.Name.Local, URI: a.Value})
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					n.NSDecls = append(n.NSDecls, samlNSDecl{Prefix: "", URI: a.Value})
				default:
					n.Attrs = append(n.Attrs, samlAttr{Prefix: a.Name.Space, Local: a.Name.Local, Value: a.Value})
				}
			}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, n)
			} else if root == nil {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Text += string(t)
			}
		}
	}
	if root == nil {
		return nil, errors.New("saml: empty xml document")
	}
	return root, nil
}

func (n *samlNode) attr(local string) string {
	for _, a := range n.Attrs {
		if strings.EqualFold(a.Local, local) {
			return a.Value
		}
	}
	return ""
}

// find walks the subtree looking for the first node matching local name.
func (n *samlNode) find(local string) *samlNode {
	if n == nil {
		return nil
	}
	if n.Local == local {
		return n
	}
	for _, c := range n.Children {
		if f := c.find(local); f != nil {
			return f
		}
	}
	return nil
}

// findDirect returns the first direct child matching local name.
func (n *samlNode) findDirect(local string) *samlNode {
	if n == nil {
		return nil
	}
	for _, c := range n.Children {
		if c.Local == local {
			return c
		}
	}
	return nil
}

// --- Exclusive XML canonicalization (best effort, subset sufficient for SAML
// assertions produced by common IdPs) -----------------------------------------

type c14nOpts struct {
	skip func(*samlNode) bool
}

func (n *samlNode) canonicalize(opts c14nOpts) string {
	var b strings.Builder
	parent := n.ParentScope
	if parent == nil {
		parent = map[string]string{}
	}
	n.canonicalizeInto(&b, parent, map[string]string{}, opts)
	return b.String()
}

func (n *samlNode) canonicalizeInto(b *strings.Builder, parentScope, rendered map[string]string, opts c14nOpts) {
	if opts.skip != nil && opts.skip(n) {
		return
	}
	scope := make(map[string]string, len(parentScope)+len(n.NSDecls))
	for k, v := range parentScope {
		scope[k] = v
	}
	for _, d := range n.NSDecls {
		scope[d.Prefix] = d.URI
	}
	// Determine visibly utilized prefixes.
	utilized := map[string]bool{}
	if n.Prefix == "" {
		if scope[""] != "" {
			utilized[""] = true
		}
	} else if n.Prefix != "xml" {
		utilized[n.Prefix] = true
	}
	for _, a := range n.Attrs {
		if a.Prefix != "" && a.Prefix != "xml" {
			utilized[a.Prefix] = true
		}
	}
	// Namespace declarations to emit: utilized prefixes whose URI differs from
	// an ancestor's rendered declaration.
	emitted := make(map[string]string, len(rendered))
	for k, v := range rendered {
		emitted[k] = v
	}
	var prefixes []string
	for p := range utilized {
		uri := scope[p]
		if p == "" && uri == "" {
			continue
		}
		if rendered[p] == uri {
			continue
		}
		prefixes = append(prefixes, p)
	}
	sortStrings(prefixes)
	qname := n.Local
	if n.Prefix != "" {
		qname = n.Prefix + ":" + n.Local
	}
	b.WriteString("<")
	b.WriteString(qname)
	for _, p := range prefixes {
		if p == "" {
			b.WriteString(` xmlns="`)
		} else {
			b.WriteString(" xmlns:" + p + `="`)
		}
		b.WriteString(escapeAttrC14N(scope[p]))
		b.WriteString(`"`)
		emitted[p] = scope[p]
	}

	// Attributes sorted by namespace URI then local name.
	attrs := make([]samlAttr, len(n.Attrs))
	copy(attrs, n.Attrs)
	sortAttrs(attrs, scope)
	for _, a := range attrs {
		name := a.Local
		if a.Prefix != "" {
			name = a.Prefix + ":" + a.Local
		}
		b.WriteString(" ")
		b.WriteString(name)
		b.WriteString(`="`)
		b.WriteString(escapeAttrC14N(a.Value))
		b.WriteString(`"`)
	}
	b.WriteString(">")
	b.WriteString(escapeTextC14N(n.Text))
	for _, c := range n.Children {
		c.canonicalizeInto(b, scope, emitted, opts)
	}
	b.WriteString("</")
	b.WriteString(qname)
	b.WriteString(">")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func sortAttrs(attrs []samlAttr, scope map[string]string) {
	key := func(a samlAttr) (string, string) {
		ns := ""
		if a.Prefix != "" {
			ns = scope[a.Prefix]
		}
		return ns, a.Local
	}
	for i := 1; i < len(attrs); i++ {
		for j := i; j > 0; j-- {
			ns1, l1 := key(attrs[j])
			ns0, l0 := key(attrs[j-1])
			if ns1 < ns0 || (ns1 == ns0 && l1 < l0) {
				attrs[j], attrs[j-1] = attrs[j-1], attrs[j]
			} else {
				break
			}
		}
	}
}

func escapeAttrC14N(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '"':
			b.WriteString("&quot;")
		case '\t':
			b.WriteString("&#x9;")
		case '\n':
			b.WriteString("&#xA;")
		case '\r':
			b.WriteString("&#xD;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func escapeTextC14N(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '\r':
			b.WriteString("&#xD;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// --- Signature verification -----------------------------------------------------

func findNodeByID(n *samlNode, id string) *samlNode {
	if n == nil || id == "" {
		return nil
	}
	if n.attr("ID") == id {
		return n
	}
	for _, c := range n.Children {
		if f := findNodeByID(c, id); f != nil {
			return f
		}
	}
	return nil
}

func loadSAMLCert(value string) (*x509.Certificate, error) {
	value = strings.TrimSpace(value)
	var der []byte
	if strings.Contains(value, "BEGIN CERTIFICATE") {
		block, _ := pem.Decode([]byte(value))
		if block == nil {
			return nil, errors.New("saml: invalid certificate PEM")
		}
		der = block.Bytes
	} else {
		clean := strings.Map(func(r rune) rune {
			if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
				return -1
			}
			return r
		}, value)
		b, err := base64.StdEncoding.DecodeString(clean)
		if err != nil {
			return nil, fmt.Errorf("saml: decode certificate: %w", err)
		}
		der = b
	}
	return x509.ParseCertificate(der)
}

func hashFromSigMethod(alg string) (crypto.Hash, error) {
	switch {
	case strings.Contains(alg, "sha256"):
		return crypto.SHA256, nil
	case strings.Contains(alg, "sha384"):
		return crypto.SHA384, nil
	case strings.Contains(alg, "sha512"):
		return crypto.SHA512, nil
	case strings.Contains(alg, "sha1"):
		return crypto.SHA1, nil
	}
	return 0, fmt.Errorf("saml: unsupported signature method %q", alg)
}

func digestFor(h crypto.Hash, data []byte) []byte {
	switch h {
	case crypto.SHA1:
		s := sha1.Sum(data)
		return s[:]
	case crypto.SHA256:
		s := sha256.Sum256(data)
		return s[:]
	case crypto.SHA384:
		s := sha512.Sum384(data)
		return s[:]
	case crypto.SHA512:
		s := sha512.Sum512(data)
		return s[:]
	}
	return nil
}

// verifyEnvelopedSignature verifies the ds:Signature that is a direct child of
// `container`. The signature must reference `container` itself (either via its
// ID or an empty URI for the whole document), preventing wrapping attacks.
func verifyEnvelopedSignature(docRoot, container *samlNode, cert *x509.Certificate, now time.Time) error {
	sig := container.findDirect("Signature")
	if sig == nil {
		return errors.New("saml: no signature on element")
	}
	signedInfo := sig.find("SignedInfo")
	if signedInfo == nil {
		return errors.New("saml: missing SignedInfo")
	}
	sigValNode := sig.find("SignatureValue")
	if sigValNode == nil {
		return errors.New("saml: missing SignatureValue")
	}
	ref := signedInfo.find("Reference")
	if ref == nil {
		return errors.New("saml: missing Reference")
	}
	uri := strings.TrimSpace(ref.attr("URI"))
	digestMethodNode := ref.find("DigestMethod")
	digestValueNode := ref.find("DigestValue")
	if digestMethodNode == nil || digestValueNode == nil {
		return errors.New("saml: incomplete Reference")
	}
	if uri != "" {
		if !strings.HasPrefix(uri, "#") {
			return fmt.Errorf("saml: unsupported reference %q", uri)
		}
		target := findNodeByID(docRoot, uri[1:])
		if target == nil {
			return fmt.Errorf("saml: reference %q not found", uri)
		}
		if target != container {
			return errors.New("saml: signature reference does not point to the signed element")
		}
	} else if container != docRoot {
		return errors.New("saml: empty reference on nested signature")
	}
	// Enveloped transform: exclude only this Signature element from the digest.
	canon := container.canonicalize(c14nOpts{skip: func(n *samlNode) bool { return n == sig }})
	h, err := hashFromSigMethod(digestMethodNode.attr("Algorithm"))
	if err != nil {
		return err
	}
	sum := digestFor(h, []byte(canon))
	want := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, digestValueNode.Text)
	if base64.StdEncoding.EncodeToString(sum) != want {
		return errors.New("saml: digest mismatch")
	}
	sigMethodNode := signedInfo.find("SignatureMethod")
	if sigMethodNode == nil {
		return errors.New("saml: missing SignatureMethod")
	}
	sh, err := hashFromSigMethod(sigMethodNode.attr("Algorithm"))
	if err != nil {
		return err
	}
	signedCanon := signedInfo.canonicalize(c14nOpts{})
	sigBytes, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(sigValNode.Text), ""))
	if err != nil {
		return fmt.Errorf("saml: decode signature: %w", err)
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return errors.New("saml: IdP certificate is not RSA")
	}
	if err := rsa.VerifyPKCS1v15(pub, sh, digestFor(sh, []byte(signedCanon)), sigBytes); err != nil {
		return fmt.Errorf("saml: signature verification failed: %w", err)
	}
	return nil
}

// ParseSAMLResponse validates a base64-decoded SAML Response and returns the
// authenticated identity. It requires a valid XML signature on the Assertion
// or the Response.
func ParseSAMLResponse(cfg config.SAMLConfig, expectedEntityID string, expectedACS string, rawXML []byte, now time.Time) (*SAMLIdentity, error) {
	doc, err := parseSAMLXML(rawXML)
	if err != nil {
		return nil, err
	}
	if doc.Local != "Response" {
		return nil, fmt.Errorf("saml: unexpected root element %q", doc.Local)
	}
	cert, err := loadSAMLCert(cfg.IdPCertificate)
	if err != nil {
		return nil, err
	}
	// Status must be Success.
	status := doc.find("StatusCode")
	if status == nil || status.attr("Value") != statusOK {
		return nil, errors.New("saml: assertion status is not success")
	}
	assertion := doc.find("Assertion")
	if assertion == nil {
		return nil, errors.New("saml: response contains no assertion")
	}
	// Require a valid signature on the assertion (preferred) or the response.
	sigOK := false
	if assertion.findDirect("Signature") != nil {
		if err := verifyEnvelopedSignature(doc, assertion, cert, now); err != nil {
			return nil, err
		}
		sigOK = true
	} else if doc.findDirect("Signature") != nil {
		if err := verifyEnvelopedSignature(doc, doc, cert, now); err != nil {
			return nil, err
		}
		sigOK = true
	}
	if !sigOK {
		return nil, errors.New("saml: assertion is not signed")
	}
	// Conditions: time window and audience.
	if cond := assertion.find("Conditions"); cond != nil {
		skew := 3 * time.Minute
		if nb := cond.attr("NotBefore"); nb != "" {
			if t, err := time.Parse(time.RFC3339, nb); err == nil && now.Add(skew).Before(t) {
				return nil, errors.New("saml: assertion not yet valid")
			}
		}
		if noa := cond.attr("NotOnOrAfter"); noa != "" {
			if t, err := time.Parse(time.RFC3339, noa); err == nil && !now.Add(-skew).Before(t) {
				return nil, errors.New("saml: assertion expired")
			}
		}
		if expectedEntityID != "" {
			if aud := cond.find("Audience"); aud != nil && strings.TrimSpace(aud.Text) != "" {
				if strings.TrimSpace(aud.Text) != expectedEntityID {
					return nil, errors.New("saml: audience mismatch")
				}
			}
		}
	}
	// Issuer check (optional but recommended when configured).
	issuer := ""
	if iss := assertion.find("Issuer"); iss != nil {
		issuer = strings.TrimSpace(iss.Text)
	}
	if cfg.IdPEntityID != "" && issuer != "" && issuer != cfg.IdPEntityID {
		return nil, fmt.Errorf("saml: issuer %q does not match configured IdP", issuer)
	}
	ident := &SAMLIdentity{Issuer: issuer}
	// Subject NameID.
	if subj := assertion.find("Subject"); subj != nil {
		if nid := subj.find("NameID"); nid != nil {
			ident.Subject = strings.TrimSpace(nid.Text)
		}
	}
	emailAttr := strings.ToLower(strings.TrimSpace(cfg.AttributeEmail))
	if emailAttr == "" {
		emailAttr = "email"
	}
	nameAttr := strings.ToLower(strings.TrimSpace(cfg.AttributeName))
	if nameAttr == "" {
		nameAttr = "displayname"
	}
	if stmt := assertion.find("AttributeStatement"); stmt != nil {
		var walk func(*samlNode)
		walk = func(n *samlNode) {
			if n.Local == "Attribute" {
				name := strings.ToLower(strings.TrimSpace(n.attr("Name")))
				friendly := strings.ToLower(strings.TrimSpace(n.attr("FriendlyName")))
				val := ""
				for _, c := range n.Children {
					if c.Local == "AttributeValue" {
						val = strings.TrimSpace(c.Text)
						break
					}
				}
				switch {
				case name == emailAttr || friendly == emailAttr || (emailAttr == "email" && (name == "mail" || name == "emailaddress" || strings.HasSuffix(name, "emailaddress"))):
					if val != "" {
						ident.Email = strings.ToLower(val)
					}
				case name == nameAttr || friendly == nameAttr || (nameAttr == "displayname" && (name == "name" || friendly == "name" || name == "cn")):
					if val != "" {
						ident.Name = val
					}
				}
			}
			for _, c := range n.Children {
				walk(c)
			}
		}
		walk(stmt)
	}
	if ident.Email == "" && strings.Contains(ident.Subject, "@") {
		ident.Email = strings.ToLower(ident.Subject)
	}
	if ident.Email == "" {
		return nil, errors.New("saml: no email attribute or email NameID in assertion")
	}
	if ident.Subject == "" {
		ident.Subject = ident.Email
	}
	if ident.Name == "" {
		if i := strings.Index(ident.Email, "@"); i > 0 {
			ident.Name = ident.Email[:i]
		}
	}
	return ident, nil
}
