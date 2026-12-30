package gateway

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
)

func TestSCIMProvisioning(t *testing.T) {
	p := newTestPlatform(t, func(o *HTTPServerOptions) {
		o.SCIM = config.SCIMConfig{Enabled: true, Token: "scim-secret"}
	})
	auth := map[string]string{"Authorization": "Bearer scim-secret"}

	// Missing token is rejected with 401 and a WWW-Authenticate challenge.
	rec := doRequest(t, p.srv, http.MethodGet, "/scim/v2/Users", "", nil)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("unauthenticated SCIM = %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	// Wrong token is rejected too.
	rec = doRequest(t, p.srv, http.MethodGet, "/scim/v2/Users", "", map[string]string{"Authorization": "Bearer nope"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token SCIM = %d", rec.Code)
	}

	// X-API-Key is accepted as an alternative credential.
	rec = doRequest(t, p.srv, http.MethodGet, "/scim/v2/ServiceProviderConfig", "", map[string]string{"X-API-Key": "scim-secret"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "application/scim+json") {
		t.Fatalf("ServiceProviderConfig = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	var spc map[string]any
	decodeJSONBody(t, rec, &spc)
	if spc["patch"] == nil || spc["filter"] == nil {
		t.Fatalf("ServiceProviderConfig missing capabilities: %v", spc)
	}

	// Create a user.
	rec = doRequest(t, p.srv, http.MethodPost, "/scim/v2/Users",
		`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"Bob@Example.com","name":{"formatted":"Bob Smith"}}`, auth)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID         string `json:"id"`
		UserName   string `json:"userName"`
		DisplayNam string `json:"displayName"`
		Active     bool   `json:"active"`
		Emails     []struct {
			Value string `json:"value"`
		} `json:"emails"`
	}
	decodeJSONBody(t, rec, &created)
	if created.ID == "" || created.UserName != "bob@example.com" || created.DisplayNam != "Bob Smith" || !created.Active {
		t.Fatalf("created resource = %+v", created)
	}
	if len(created.Emails) != 1 || created.Emails[0].Value != "bob@example.com" {
		t.Fatalf("created emails = %+v", created.Emails)
	}

	// Duplicate userName conflicts.
	rec = doRequest(t, p.srv, http.MethodPost, "/scim/v2/Users",
		`{"userName":"bob@example.com"}`, auth)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate create = %d %s", rec.Code, rec.Body.String())
	}

	// Filter by userName returns exactly the created user.
	rec = doRequest(t, p.srv, http.MethodGet, `/scim/v2/Users?filter=`+url.QueryEscape(`userName eq "bob@example.com"`), "", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("list filter = %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		TotalResults int `json:"totalResults"`
		Resources    []struct {
			ID string `json:"id"`
		} `json:"Resources"`
	}
	decodeJSONBody(t, rec, &list)
	if list.TotalResults != 1 || len(list.Resources) != 1 || list.Resources[0].ID != created.ID {
		t.Fatalf("filtered list = %+v", list)
	}

	// PATCH: deactivate the user.
	rec = doRequest(t, p.srv, http.MethodPatch, "/scim/v2/Users/"+created.ID,
		`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`, auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch active = %d %s", rec.Code, rec.Body.String())
	}
	var patched struct {
		Active bool `json:"active"`
	}
	decodeJSONBody(t, rec, &patched)
	if patched.Active {
		t.Fatal("PATCH active=false did not deactivate the user")
	}
	id, _ := strconv.ParseInt(created.ID, 10, 64)
	u, err := p.db.UserByID(t.Context(), id)
	if err != nil || u.Status != "disabled" {
		t.Fatalf("stored user after patch = %+v err=%v", u, err)
	}

	// PATCH: rename via emails.
	rec = doRequest(t, p.srv, http.MethodPatch, "/scim/v2/Users/"+created.ID,
		`{"Operations":[{"op":"replace","path":"emails","value":[{"value":"bob2@example.com","primary":true}]}]}`, auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch emails = %d %s", rec.Code, rec.Body.String())
	}
	decodeJSONBody(t, rec, &patched)
	if u2, _ := p.db.UserByID(t.Context(), id); u2 == nil || u2.Email != "bob2@example.com" {
		t.Fatalf("email after patch = %+v", u2)
	}

	// DELETE soft-disables the account.
	rec = doRequest(t, p.srv, http.MethodDelete, "/scim/v2/Users/"+created.ID, "", auth)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete user = %d %s", rec.Code, rec.Body.String())
	}
	if u3, _ := p.db.UserByID(t.Context(), id); u3 == nil || u3.Status != "disabled" {
		t.Fatalf("user after delete = %+v", u3)
	}

	// Unknown IDs return 404.
	rec = doRequest(t, p.srv, http.MethodGet, "/scim/v2/Users/999999", "", auth)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing user = %d", rec.Code)
	}

	// Groups returns a valid empty ListResponse.
	rec = doRequest(t, p.srv, http.MethodGet, "/scim/v2/Groups", "", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("groups = %d", rec.Code)
	}
	var groups struct {
		TotalResults int `json:"totalResults"`
	}
	decodeJSONBody(t, rec, &groups)
	if groups.TotalResults != 0 {
		t.Fatalf("groups totalResults = %d", groups.TotalResults)
	}
}

func TestSCIMDisabled(t *testing.T) {
	p := newTestPlatform(t, nil)
	rec := doRequest(t, p.srv, http.MethodGet, "/scim/v2/Users", "", map[string]string{"Authorization": "Bearer anything"})
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("disabled SCIM = %d %s", rec.Code, rec.Body.String())
	}
}

// --- SAML helpers ------------------------------------------------------------

type samlFixture struct {
	key  *rsa.PrivateKey
	cert string
}

func newSAMLFixture(t *testing.T) *samlFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "gateway-test-idp"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &samlFixture{key: key, cert: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// signedResponse builds a canonical-form SAML Response whose Assertion is
// signed with the fixture key. The digest covers the assertion exactly as the
// canonicalizer emits it (attributes sorted, namespaces declared on the root).
func (f *samlFixture) signedResponse(t *testing.T, subject, email, name, issuer, audience string, notBefore, notOnOrAfter time.Time) []byte {
	t.Helper()
	issue := time.Now().UTC().Format(time.RFC3339)
	base := `<saml:Assertion xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="_a1" IssueInstant="` + issue + `" Version="2.0">` +
		`<saml:Issuer>` + issuer + `</saml:Issuer>` +
		`<saml:Subject><saml:NameID Format="urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress">` + subject + `</saml:NameID></saml:Subject>` +
		`<saml:Conditions NotBefore="` + notBefore.UTC().Format(time.RFC3339) + `" NotOnOrAfter="` + notOnOrAfter.UTC().Format(time.RFC3339) + `"><saml:AudienceRestriction><saml:Audience>` + audience + `</saml:Audience></saml:AudienceRestriction></saml:Conditions>` +
		`<saml:AttributeStatement>` +
		`<saml:Attribute Name="email"><saml:AttributeValue>` + email + `</saml:AttributeValue></saml:Attribute>` +
		`<saml:Attribute Name="displayName"><saml:AttributeValue>` + name + `</saml:AttributeValue></saml:Attribute>` +
		`</saml:AttributeStatement></saml:Assertion>`

	sum := sha256.Sum256([]byte(base))
	digest := base64.StdEncoding.EncodeToString(sum[:])

	signedInfoXML := `<ds:SignedInfo xmlns:ds="http://www.w3.org/2000/09/xmldsig#">` +
		`<ds:CanonicalizationMethod Algorithm="http://www.w3.org/2001/10/xml-exc-c14n#"/>` +
		`<ds:SignatureMethod Algorithm="http://www.w3.org/2001/04/xmldsig-more#rsa-sha256"/>` +
		`<ds:Reference URI="#_a1"><ds:Transforms><ds:Transform Algorithm="http://www.w3.org/2000/09/xmldsig#enveloped-signature"/></ds:Transforms>` +
		`<ds:DigestMethod Algorithm="http://www.w3.org/2001/04/xmlenc#sha256"/><ds:DigestValue>` + digest + `</ds:DigestValue></ds:Reference></ds:SignedInfo>`
	signedInfoCanon := `<ds:SignedInfo xmlns:ds="http://www.w3.org/2000/09/xmldsig#">` +
		`<ds:CanonicalizationMethod Algorithm="http://www.w3.org/2001/10/xml-exc-c14n#"></ds:CanonicalizationMethod>` +
		`<ds:SignatureMethod Algorithm="http://www.w3.org/2001/04/xmldsig-more#rsa-sha256"></ds:SignatureMethod>` +
		`<ds:Reference URI="#_a1"><ds:Transforms><ds:Transform Algorithm="http://www.w3.org/2000/09/xmldsig#enveloped-signature"></ds:Transform></ds:Transforms>` +
		`<ds:DigestMethod Algorithm="http://www.w3.org/2001/04/xmlenc#sha256"></ds:DigestMethod><ds:DigestValue>` + digest + `</ds:DigestValue></ds:Reference></ds:SignedInfo>`

	siHash := sha256.Sum256([]byte(signedInfoCanon))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, siHash[:])
	if err != nil {
		t.Fatal(err)
	}
	sigXML := `<ds:Signature xmlns:ds="http://www.w3.org/2000/09/xmldsig#">` + signedInfoXML +
		`<ds:SignatureValue>` + base64.StdEncoding.EncodeToString(sig) + `</ds:SignatureValue></ds:Signature>`
	signedAssertion := strings.Replace(base, `</saml:Issuer>`, `</saml:Issuer>`+sigXML, 1)
	response := `<samlp:Response xmlns:samlp="urn:oasis:names:tc:SAML:2.0:protocol" xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="_r1" Version="2.0" IssueInstant="` + issue + `">` +
		`<saml:Issuer>` + issuer + `</saml:Issuer>` +
		`<samlp:Status><samlp:StatusCode Value="urn:oasis:names:tc:SAML:2.0:status:Success"/></samlp:Status>` +
		signedAssertion + `</samlp:Response>`
	return []byte(response)
}

func samlOpts(f *samlFixture, mutate func(*config.SAMLConfig)) HTTPServerOptions {
	cfg := config.SAMLConfig{
		Enabled:        true,
		IdPSSOURL:      "https://idp.example.com/sso",
		IdPEntityID:    "https://idp.example.com",
		IdPCertificate: f.cert,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return HTTPServerOptions{
		Version: "test",
		Logger:  discardLogger(),
		SAML:    cfg,
	}
}

// samlStart drives /api/auth/saml/start and returns the RelayState, state
// cookie, and redirect location.
func samlStart(t *testing.T, srv *HTTPServer) (relay, stateCookie, location string) {
	t.Helper()
	rec := doRequest(t, srv, http.MethodGet, "/api/auth/saml/start", "", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("saml start = %d %s", rec.Code, rec.Body.String())
	}
	location = rec.Header().Get("Location")
	u, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	if !strings.HasPrefix(location, "https://idp.example.com/sso") || u.Query().Get("SAMLRequest") == "" {
		t.Fatalf("unexpected redirect %q", location)
	}
	relay = u.Query().Get("RelayState")
	if relay == "" {
		t.Fatal("missing RelayState in redirect")
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "mb_saml_state" {
			stateCookie = c.Value
		}
	}
	if stateCookie == "" || stateCookie != relay {
		t.Fatalf("state cookie %q != relay %q", stateCookie, relay)
	}
	return relay, stateCookie, location
}

func TestSAMLProviderDisabled(t *testing.T) {
	p := newTestPlatform(t, nil)
	for _, path := range []string{"/api/auth/saml/metadata", "/api/auth/saml/start"} {
		rec := doRequest(t, p.srv, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s disabled = %d", path, rec.Code)
		}
	}
	rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/saml/acs", "RelayState=x&SAMLResponse=y", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("acs disabled = %d", rec.Code)
	}
}

func TestSAMLHTTPFlow(t *testing.T) {
	f := newSAMLFixture(t)

	// Build a platform with SAML enabled while keeping the standard test DB.
	newPlatformWithSAML := func(mutate func(*config.SAMLConfig)) *testPlatform {
		return newTestPlatform(t, func(o *HTTPServerOptions) {
			o.SAML = samlOpts(f, mutate).SAML
		})
	}

	p := newPlatformWithSAML(nil)
	// Register an admin first so the SAML user is provisioned with role=user.
	registerFirstAdmin(t, p)

	// Metadata.
	rec := doRequest(t, p.srv, http.MethodGet, "/api/auth/saml/metadata", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "AssertionConsumerService") {
		t.Fatalf("metadata = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "http://example.com/api/auth/saml/acs") {
		t.Fatalf("metadata missing ACS location: %s", rec.Body.String())
	}

	relay, stateCookie, _ := samlStart(t, p.srv)
	now := time.Now().UTC()
	entity := "http://example.com/api/auth/saml/metadata"
	raw := f.signedResponse(t, "alice-sub", "Alice@Example.com", "Alice", "https://idp.example.com", entity, now.Add(-time.Minute), now.Add(time.Minute))

	// Bad state (cookie mismatch) is rejected.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/saml/acs",
		url.Values{"RelayState": {relay}, "SAMLResponse": {base64.StdEncoding.EncodeToString(raw)}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=wrong"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("acs bad state = %d %s", rec.Code, rec.Body.String())
	}

	// Valid state and signed assertion log the user in.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/saml/acs",
		url.Values{"RelayState": {relay}, "SAMLResponse": {base64.StdEncoding.EncodeToString(raw)}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=" + stateCookie})
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("acs success = %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	c := sessionCookie(t, rec)
	me := doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", cookieHeader(c))
	var meResp struct {
		Authenticated bool `json:"authenticated"`
		User          struct {
			Email string `json:"email"`
			Name  string `json:"name"`
			Role  string `json:"role"`
		} `json:"user"`
	}
	decodeJSONBody(t, me, &meResp)
	if !meResp.Authenticated || meResp.User.Email != "alice@example.com" || meResp.User.Name != "Alice" || meResp.User.Role != "user" {
		t.Fatalf("me after saml = %+v", meResp)
	}

	// The state is single-use: replaying the same RelayState fails.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/saml/acs",
		url.Values{"RelayState": {relay}, "SAMLResponse": {base64.StdEncoding.EncodeToString(raw)}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=" + stateCookie})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("acs replay = %d %s", rec.Code, rec.Body.String())
	}

	// A second login with the same subject links to the same account.
	relay2, cookie2, _ := samlStart(t, p.srv)
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/saml/acs",
		url.Values{"RelayState": {relay2}, "SAMLResponse": {base64.StdEncoding.EncodeToString(raw)}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=" + cookie2})
	if rec.Code != http.StatusFound {
		t.Fatalf("acs second login = %d %s", rec.Code, rec.Body.String())
	}
	users, _ := p.db.ListUsers(t.Context())
	if len(users) != 2 {
		t.Fatalf("expected 2 users after two logins, got %d", len(users))
	}

	// Domain restriction rejects identities from other domains.
	restricted := newPlatformWithSAML(func(c *config.SAMLConfig) {
		c.AllowedDomains = []string{"corp.example"}
	})
	relayR, cookieR, _ := samlStart(t, restricted.srv)
	rec = doRequest(t, restricted.srv, http.MethodPost, "/api/auth/saml/acs",
		url.Values{"RelayState": {relayR}, "SAMLResponse": {base64.StdEncoding.EncodeToString(raw)}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=" + cookieR})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("domain restricted acs = %d %s", rec.Code, rec.Body.String())
	}

	// Without auto-provisioning, an unknown identity is rejected.
	noProv := newPlatformWithSAML(func(c *config.SAMLConfig) {
		off := false
		c.AutoProvision = &off
	})
	registerFirstAdmin(t, noProv)
	relayN, cookieN, _ := samlStart(t, noProv.srv)
	rec = doRequest(t, noProv.srv, http.MethodPost, "/api/auth/saml/acs",
		url.Values{"RelayState": {relayN}, "SAMLResponse": {base64.StdEncoding.EncodeToString(raw)}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=" + cookieN})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("auto_provision=false acs = %d %s", rec.Code, rec.Body.String())
	}

	// A response signed for another audience is rejected.
	badAud := f.signedResponse(t, "evil-sub", "evil@example.com", "Evil", "https://idp.example.com", "https://other-sp.example.com", now.Add(-time.Minute), now.Add(time.Minute))
	relayB, cookieB, _ := samlStart(t, p.srv)
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/saml/acs",
		url.Values{"RelayState": {relayB}, "SAMLResponse": {base64.StdEncoding.EncodeToString(badAud)}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=" + cookieB})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("audience mismatch acs = %d %s", rec.Code, rec.Body.String())
	}
}
